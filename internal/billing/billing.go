// Package billing works out what an organisation may do and takes payment through Stripe.
// It is off unless keys are set, and when it is off nothing is limited.
//
// Not paying only ever stops new work: reading, answering, approving, exporting and leaving always work.
package billing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	SeatUSD   = 20
	TrialDays = 14
	GraceDays = 14
)

// Account is what we remember about one organisation's payments. The zero value has never paid.
type Account struct {
	Customer     string    `json:"customer,omitempty"`
	Subscription string    `json:"subscription,omitempty"`
	Item         string    `json:"item,omitempty"`
	StripeStatus string    `json:"stripe_status,omitempty"`
	Seats        int       `json:"seats,omitempty"`
	PeriodEnd    time.Time `json:"period_end,omitzero"`
	Cancelling   bool      `json:"cancelling,omitempty"`
	FailedAt     time.Time `json:"failed_at,omitzero"` // when payment first failed; cleared when it is paid
	Checkout     string    `json:"checkout,omitempty"` // the open payment page, so a second one replaces it
}

// Store keeps one Account for each organisation.
type Store interface {
	BillingAccount(ctx context.Context, org string) (Account, error)
	// UpdateBillingAccount reads, changes and writes in one transaction. An error from fn changes nothing.
	UpdateBillingAccount(ctx context.Context, org string, fn func(*Account) error) error
}

// ErrNoOrg is what a Store returns for an organisation it does not have.
var ErrNoOrg = errors.New("there is no such organisation")

// ErrOff is returned by every payment call when no keys are set.
var ErrOff = errors.New("payments are not turned on for this server")

type Status struct {
	Enabled      bool       `json:"enabled"`
	Plan         string     `json:"plan"`  // free | team
	State        string     `json:"state"` // free | trial | active | grace | lapsed
	Seats        int        `json:"seats"` // paid for
	SeatsUsed    int        `json:"seats_used"`
	PriceUSD     int        `json:"price_usd"`
	TrialEnds    *time.Time `json:"trial_ends,omitempty"`
	GraceEnds    *time.Time `json:"grace_ends,omitempty"`
	PeriodEnds   *time.Time `json:"period_ends,omitempty"`
	Cancelling   bool       `json:"cancelling,omitempty"`
	CanPay       bool       `json:"can_pay"`    // show the "Start the team plan" button
	CanManage    bool       `json:"can_manage"` // show the "Cards and invoices" button
	CanAddMember bool       `json:"can_add_member"`
	CanStart     bool       `json:"can_start"`
	Notice       string     `json:"notice,omitempty"`
}

type Config struct {
	SecretKey     string
	WebhookSecret string
	PriceID       string
	APIBase       string // empty = Stripe
	Now           func() time.Time
}

type Service struct{ c Config }

func New(c Config) *Service {
	if c.APIBase == "" {
		c.APIBase = "https://api.stripe.com"
	}
	c.APIBase = strings.TrimRight(c.APIBase, "/")
	if c.Now == nil {
		c.Now = time.Now
	}
	return &Service{c}
}

// FromEnv reads the three keys. All or none: half a setup is a mistake worth stopping for.
func FromEnv(getenv func(string) string) (*Service, error) {
	c := Config{
		SecretKey:     getenv("GATEHOUSE_STRIPE_KEY"),
		WebhookSecret: getenv("GATEHOUSE_STRIPE_WEBHOOK_SECRET"),
		PriceID:       getenv("GATEHOUSE_STRIPE_PRICE"),
		APIBase:       getenv("GATEHOUSE_STRIPE_API"),
	}
	set := 0
	for _, v := range []string{c.SecretKey, c.WebhookSecret, c.PriceID} {
		if v != "" {
			set++
		}
	}
	if set != 0 && set != 3 {
		return nil, errors.New("payments need all three of GATEHOUSE_STRIPE_KEY, GATEHOUSE_STRIPE_WEBHOOK_SECRET and GATEHOUSE_STRIPE_PRICE. Set the missing ones, or none to keep payments off")
	}
	return New(c), nil
}

func (s *Service) Enabled() bool {
	return s != nil && s.c.SecretKey != "" && s.c.WebhookSecret != "" && s.c.PriceID != ""
}

func live(stripeStatus string) bool {
	switch stripeStatus {
	case "active", "trialing", "past_due", "unpaid":
		return true
	}
	return false
}

// Status says what an organisation may do. seatsUsed counts everyone who is not a viewer.
func (s *Service) Status(a Account, seatsUsed int, created time.Time) Status {
	st := Status{Plan: "free", State: "free", SeatsUsed: seatsUsed, PriceUSD: SeatUSD, CanAddMember: true, CanStart: true}
	if !s.Enabled() {
		return st
	}
	now := s.c.Now()
	st.Enabled = true
	st.CanManage = a.Subscription != ""
	st.CanPay = !live(a.StripeStatus)

	if live(a.StripeStatus) {
		st.Plan, st.State, st.Seats, st.Cancelling = "team", "active", a.Seats, a.Cancelling
		if !a.PeriodEnd.IsZero() {
			st.PeriodEnds = &a.PeriodEnd
		}
		if a.Cancelling && st.PeriodEnds != nil {
			st.Notice = "The team plan ends on " + day(a.PeriodEnd) + ". You can turn it back on until then."
		}
		if a.StripeStatus != "past_due" && a.StripeStatus != "unpaid" {
			return st
		}
		end := a.FailedAt.AddDate(0, 0, GraceDays)
		st.GraceEnds = &end
		if now.Before(end) {
			st.State = "grace"
			st.Notice = "The last payment did not go through. Everything keeps working until " + day(end) + ". Please update the card."
			return st
		}
		return lapse(st, "The last payment did not go through, so new tasks are paused for the team. Your work and history are all still here. Update the card to carry on.")
	}

	if end := a.FailedAt.AddDate(0, 0, GraceDays); !a.FailedAt.IsZero() && now.Before(end) {
		st.Plan, st.State, st.GraceEnds = "team", "grace", &end
		st.Notice = "The team plan stopped because a payment did not go through. Everything keeps working until " + day(end) + ". Please start the plan again."
		return st
	}
	trialEnd := created.AddDate(0, 0, TrialDays)
	if a.Subscription == "" && now.Before(trialEnd) {
		st.TrialEnds = &trialEnd
		if seatsUsed > 1 {
			st.Plan, st.State = "team", "trial"
			st.Notice = fmt.Sprintf("Team trial until %s. After that it is $%d a person each month. One person is always free.", day(trialEnd), SeatUSD)
		}
		return st
	}
	st.CanAddMember = false
	if seatsUsed > 1 {
		return lapse(st, fmt.Sprintf("New tasks are paused because this team has %d people and no plan. Your work and history are all still here. Start the team plan ($%d a person each month), or go down to one person to use it free.", seatsUsed, SeatUSD))
	}
	return st
}

func lapse(st Status, notice string) Status {
	st.State, st.Notice, st.CanAddMember = "lapsed", notice, false
	st.CanStart = st.SeatsUsed <= 1 // one person is always free
	return st
}

func day(t time.Time) string { return t.UTC().Format("2 January 2006") }
