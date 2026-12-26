package billing

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Pinned, so a change on Stripe's side cannot change what the replies look like.
const apiVersion = "2024-06-20"

var client = &http.Client{Timeout: 20 * time.Second}

type subscription struct {
	ID                string            `json:"id"`
	Customer          string            `json:"customer"`
	Status            string            `json:"status"`
	CancelAtPeriodEnd bool              `json:"cancel_at_period_end"`
	CurrentPeriodEnd  int64             `json:"current_period_end"`
	Metadata          map[string]string `json:"metadata"`
	Items             struct {
		Data []struct {
			ID               string `json:"id"`
			Quantity         int    `json:"quantity"`
			CurrentPeriodEnd int64  `json:"current_period_end"` // newer versions keep it here
		} `json:"data"`
	} `json:"items"`
}

func (s *Service) call(ctx context.Context, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, s.c.APIBase+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.c.SecretKey)
	req.Header.Set("Stripe-Version", apiVersion)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Idempotency-Key", rand.Text())
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach the payment service, please try again: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("could not read the payment service's reply, please try again: %w", err)
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct{ Message, Code string }
		}
		_ = json.Unmarshal(raw, &e)
		return fmt.Errorf("the payment service refused (%d %s): %s", resp.StatusCode, e.Error.Code, e.Error.Message)
	}
	return json.Unmarshal(raw, out)
}

// Verify checks that the price customers are charged is the price we show them.
func (s *Service) Verify(ctx context.Context) error {
	if !s.Enabled() {
		return nil
	}
	var p struct {
		Active     bool   `json:"active"`
		Currency   string `json:"currency"`
		UnitAmount int    `json:"unit_amount"`
		Recurring  *struct {
			Interval      string `json:"interval"`
			IntervalCount int    `json:"interval_count"`
		} `json:"recurring"`
	}
	if err := s.call(ctx, "GET", "/v1/prices/"+url.PathEscape(s.c.PriceID), nil, &p); err != nil {
		return err
	}
	if !p.Active || p.Currency != "usd" || p.UnitAmount != SeatUSD*100 || p.Recurring == nil ||
		p.Recurring.Interval != "month" || p.Recurring.IntervalCount != 1 {
		return fmt.Errorf("the Stripe price %s is not $%d a month for each seat, which is what people are shown", s.c.PriceID, SeatUSD)
	}
	return nil
}

// Checkout gives the address of Stripe's payment page. A team that already pays gets the "cards and invoices" page
// instead, so nobody can end up paying twice.
func (s *Service) Checkout(ctx context.Context, st Store, org, email, returnURL string, seats int) (string, error) {
	if !s.Enabled() {
		return "", ErrOff
	}
	a, err := st.BillingAccount(ctx, org)
	if err != nil {
		return "", err
	}
	if live(a.StripeStatus) {
		return s.Portal(ctx, st, org, returnURL)
	}
	if a.Customer == "" {
		var c struct{ ID string }
		if err := s.call(ctx, "POST", "/v1/customers", url.Values{"email": {email}, "metadata[org]": {org}}, &c); err != nil {
			return "", err
		}
		err := st.UpdateBillingAccount(ctx, org, func(x *Account) error {
			if x.Customer == "" {
				x.Customer = c.ID
			}
			a = *x
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	if a.Checkout != "" {
		if err := s.closeCheckout(ctx, a.Checkout); err != nil {
			return "", err
		}
	}
	form := url.Values{
		"mode":                             {"subscription"},
		"customer":                         {a.Customer},
		"client_reference_id":              {org},
		"line_items[0][price]":             {s.c.PriceID},
		"line_items[0][quantity]":          {strconv.Itoa(max(seats, 1))},
		"subscription_data[metadata][org]": {org},
		"success_url":                      {withQuery(returnURL, "paid=1")},
		"cancel_url":                       {returnURL},
	}
	var session struct{ ID, URL string }
	if err := s.call(ctx, "POST", "/v1/checkout/sessions", form, &session); err != nil {
		return "", err
	}
	return session.URL, st.UpdateBillingAccount(ctx, org, func(x *Account) error { x.Checkout = session.ID; return nil })
}

// closeCheckout makes sure an earlier payment page can no longer be paid.
func (s *Service) closeCheckout(ctx context.Context, id string) error {
	path := "/v1/checkout/sessions/" + url.PathEscape(id)
	var session struct{ Status string }
	if err := s.call(ctx, "GET", path, nil, &session); err != nil {
		return err
	}
	switch session.Status {
	case "open":
		return s.call(ctx, "POST", path+"/expire", url.Values{}, &session)
	case "complete":
		// Usually the news is on its way; an old, cancelled subscription also ends up here, with the news long since in.
		var full struct{ Subscription string }
		if err := s.call(ctx, "GET", path, nil, &full); err != nil {
			return err
		}
		var sub subscription
		if err := s.call(ctx, "GET", "/v1/subscriptions/"+url.PathEscape(full.Subscription), nil, &sub); err != nil {
			return err
		}
		if live(sub.Status) {
			return errors.New("your payment has gone through and is being recorded. Please reload in a minute")
		}
	}
	return nil
}

func withQuery(u, q string) string {
	if strings.Contains(u, "?") {
		return u + "&" + q
	}
	return u + "?" + q
}

// Portal gives the address of Stripe's own page for cards, invoices and cancelling.
func (s *Service) Portal(ctx context.Context, st Store, org, returnURL string) (string, error) {
	if !s.Enabled() {
		return "", ErrOff
	}
	a, err := st.BillingAccount(ctx, org)
	if err != nil {
		return "", err
	}
	if a.Customer == "" {
		return "", errors.New("there is nothing to manage yet: this organisation has never paid")
	}
	var p struct{ URL string }
	err = s.call(ctx, "POST", "/v1/billing_portal/sessions", url.Values{"customer": {a.Customer}, "return_url": {returnURL}}, &p)
	return p.URL, err
}

// SetSeats tells Stripe how many people to charge for from now on. Call it after someone joins, leaves or changes role.
func (s *Service) SetSeats(ctx context.Context, st Store, org string, seats int) error {
	if !s.Enabled() {
		return nil
	}
	a, err := st.BillingAccount(ctx, org)
	seats = max(seats, 1)
	if err != nil || !live(a.StripeStatus) || a.Seats == seats {
		return err
	}
	form := url.Values{
		"items[0][id]":       {a.Item},
		"items[0][quantity]": {strconv.Itoa(seats)},
		"proration_behavior": {"create_prorations"},
	}
	var sub subscription
	if err := s.call(ctx, "POST", "/v1/subscriptions/"+url.PathEscape(a.Subscription), form, &sub); err != nil {
		return err
	}
	return s.apply(ctx, st, org, sub)
}

func (s *Service) apply(ctx context.Context, st Store, org string, sub subscription) error {
	return st.UpdateBillingAccount(ctx, org, func(a *Account) error {
		if a.Subscription != "" && a.Subscription != sub.ID {
			if !live(sub.Status) {
				return nil // late news about an old subscription
			}
			if live(a.StripeStatus) {
				return fmt.Errorf("organisation %s has two live subscriptions, %s and %s: cancel one in Stripe", org, a.Subscription, sub.ID)
			}
		}
		a.Subscription, a.Customer, a.StripeStatus, a.Cancelling = sub.ID, sub.Customer, sub.Status, sub.CancelAtPeriodEnd
		end := sub.CurrentPeriodEnd
		if len(sub.Items.Data) > 0 {
			it := sub.Items.Data[0]
			a.Item, a.Seats = it.ID, it.Quantity
			end = max(end, it.CurrentPeriodEnd)
		}
		if end > 0 {
			a.PeriodEnd = time.Unix(end, 0).UTC()
		}
		switch sub.Status {
		case "past_due", "unpaid":
			if a.FailedAt.IsZero() {
				a.FailedAt = s.c.Now().UTC()
			}
		case "active", "trialing":
			a.FailedAt = time.Time{}
		}
		if live(sub.Status) {
			a.Checkout = ""
		}
		return nil
	})
}

// Webhook receives Stripe's news. The message is only a hint that something changed: the facts are then asked for
// again, so late, repeated or out-of-order messages do no harm.
func (s *Service) Webhook(st Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Enabled() {
			http.Error(w, "payments are not turned on", http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, "the message is too large", http.StatusRequestEntityTooLarge)
			return
		}
		if !signed(body, r.Header.Get("Stripe-Signature"), s.c.WebhookSecret, s.c.Now()) {
			http.Error(w, "the signature does not match", http.StatusBadRequest)
			return
		}
		if err := s.news(r.Context(), st, body); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError) // Stripe sends it again later
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

func (s *Service) news(ctx context.Context, st Store, body []byte) error {
	var ev struct {
		Type string
		Data struct {
			Object struct{ ID, Subscription string }
		}
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return err
	}
	id := ""
	switch ev.Type {
	case "checkout.session.completed":
		id = ev.Data.Object.Subscription
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
		"customer.subscription.paused", "customer.subscription.resumed":
		id = ev.Data.Object.ID
	}
	if id == "" {
		return nil
	}
	var sub subscription
	if err := s.call(ctx, "GET", "/v1/subscriptions/"+url.PathEscape(id), nil, &sub); err != nil {
		return err
	}
	org := sub.Metadata["org"]
	if org == "" {
		return nil // something else sold from the same Stripe account
	}
	if err := s.apply(ctx, st, org, sub); err != nil && !errors.Is(err, ErrNoOrg) {
		return err
	}
	return nil
}

func signed(body []byte, header, secret string, now time.Time) bool {
	var stamp string
	var sums []string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			stamp = v
		case "v1":
			sums = append(sums, v)
		}
	}
	at, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || now.Sub(time.Unix(at, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	want := mac.Sum(nil)
	for _, sum := range sums {
		if got, err := hex.DecodeString(sum); err == nil && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}
