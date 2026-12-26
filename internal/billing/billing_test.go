package billing_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gatehouse/internal/billing"
	"gatehouse/internal/billing/billingtest"
)

type memStore struct {
	mu sync.Mutex
	m  map[string]billing.Account
}

func (s *memStore) BillingAccount(_ context.Context, org string) (billing.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.m[org]
	if !ok {
		return a, billing.ErrNoOrg
	}
	return a, nil
}

func (s *memStore) UpdateBillingAccount(_ context.Context, org string, fn func(*billing.Account) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.m[org]
	if !ok {
		return billing.ErrNoOrg
	}
	if err := fn(&a); err != nil {
		return err
	}
	s.m[org] = a
	return nil
}

type rig struct {
	*testing.T
	f    *billingtest.Stripe
	s    *billing.Service
	st   *memStore
	hook http.Handler
}

func newRig(t *testing.T) *rig {
	f, st := billingtest.Start(t), &memStore{m: map[string]billing.Account{"org1": {}, "org2": {}}}
	return &rig{t, f, f.Service, st, f.Service.Webhook(st)}
}

func (r *rig) news(kind, sub string) {
	r.Helper()
	if c := r.f.News(r.hook, kind, sub); c != 200 {
		r.Fatalf("%s: got %d", kind, c)
	}
}

func (r *rig) changed(sub string) { r.Helper(); r.news("customer.subscription.updated", sub) }

func (r *rig) status(org string, seats int) billing.Status {
	return r.s.Status(r.st.m[org], seats, r.f.Now.AddDate(0, 0, -100))
}

func (r *rig) checkout(org string, seats int) string {
	r.Helper()
	u, err := r.s.Checkout(context.Background(), r.st, org, "a@example.com", "https://hub.example/#/billing", seats)
	if err != nil {
		r.Fatal(err)
	}
	return u
}

func (r *rig) subscribe(org string, seats int) string {
	r.Helper()
	sub := r.f.Pay(r.checkout(org, seats))
	r.news("checkout.session.completed", sub)
	return sub
}

func TestOffMeansNoLimits(t *testing.T) {
	s, err := billing.FromEnv(func(string) string { return "" })
	if err != nil || s.Enabled() {
		t.Fatal("should be off", err)
	}
	st := s.Status(billing.Account{}, 50, time.Time{})
	if !st.CanStart || !st.CanAddMember || st.Notice != "" || st.CanPay {
		t.Fatalf("%+v", st)
	}
	if _, err := s.Checkout(context.Background(), nil, "o", "", "", 1); err != billing.ErrOff {
		t.Fatal(err)
	}
	if _, err := billing.FromEnv(func(k string) string { return map[string]string{"GATEHOUSE_STRIPE_KEY": "x"}[k] }); err == nil {
		t.Fatal("half a setup must be an error")
	}
}

func TestPlansWithoutPaying(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct {
		seats, age int
		state      string
		start, add bool
	}{
		{1, 0, "free", true, true}, {1, 100, "free", true, false}, {3, 5, "trial", true, true},
		{3, 14, "lapsed", false, false}, {3, 13, "trial", true, true},
	} {
		st := r.s.Status(billing.Account{}, c.seats, r.f.Now.AddDate(0, 0, -c.age))
		if st.State != c.state || st.CanStart != c.start || st.CanAddMember != c.add || !st.CanPay {
			t.Errorf("%+v: got %+v", c, st)
		}
	}
}

func TestPaySeatsFailRecoverCancel(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	sub := r.subscribe("org1", 3)
	if st := r.status("org1", 3); st.State != "active" || st.Seats != 3 || !st.CanStart || !st.CanManage || st.CanPay {
		t.Fatalf("%+v", st)
	}
	if err := r.s.SetSeats(ctx, r.st, "org1", 4); err != nil || r.status("org1", 4).Seats != 4 {
		t.Fatal(err, r.status("org1", 4))
	}
	// A team that already pays is sent to manage its plan, never to pay again.
	if u, err := r.s.Checkout(ctx, r.st, "org1", "", "https://h/", 4); err != nil || !strings.Contains(u, "billing.example") {
		t.Fatal(u, err)
	}

	r.f.Set(sub, "status", "past_due")
	r.changed(sub)
	r.f.Now = r.f.Now.AddDate(0, 0, 13)
	r.changed(sub) // repeated news does not restart the grace time
	if st := r.status("org1", 4); st.State != "grace" || !st.CanStart || !st.CanAddMember {
		t.Fatalf("%+v", st)
	}
	r.f.Now = r.f.Now.AddDate(0, 0, 1)
	if st := r.status("org1", 4); st.State != "lapsed" || st.CanStart || st.CanAddMember {
		t.Fatalf("%+v", st)
	}
	if st := r.status("org1", 1); !st.CanStart {
		t.Fatal("one person can always work")
	}
	r.f.Set(sub, "status", "active")
	r.changed(sub)
	if st := r.status("org1", 4); st.State != "active" || st.Notice != "" {
		t.Fatalf("%+v", st)
	}

	r.f.Set(sub, "cancel_at_period_end", true)
	r.changed(sub)
	if st := r.status("org1", 4); st.State != "active" || !st.Cancelling || !st.CanStart {
		t.Fatalf("%+v", st)
	}
	r.f.Set(sub, "status", "canceled")
	r.news("customer.subscription.deleted", sub)
	if st := r.status("org1", 4); st.State != "lapsed" || !st.CanPay {
		t.Fatalf("%+v", st)
	}

	second := r.subscribe("org1", 2)
	r.changed(sub) // late news about the old one
	if a := r.st.m["org1"]; a.Subscription != second || r.status("org1", 2).State != "active" {
		t.Fatalf("%+v", a)
	}
}

func TestStripeGivingUpStillLeavesGrace(t *testing.T) {
	r := newRig(t)
	sub := r.subscribe("org1", 3)
	r.f.Set(sub, "status", "past_due")
	r.changed(sub)
	r.f.Now = r.f.Now.AddDate(0, 0, 3)
	r.f.Set(sub, "status", "canceled")
	r.changed(sub)
	if st := r.status("org1", 3); st.State != "grace" || !st.CanStart || !st.CanPay {
		t.Fatalf("%+v", st)
	}
}

func TestTwoPaymentPagesCannotBothBePaid(t *testing.T) {
	r := newRig(t)
	first := r.checkout("org1", 2)
	second := r.checkout("org1", 3)
	if !r.f.Expired(first) {
		t.Fatal("the first page should be closed")
	}
	r.f.Pay(second) // paid, but the news has not arrived
	if _, err := r.s.Checkout(context.Background(), r.st, "org1", "", "https://h/", 3); err == nil {
		t.Fatal("must not offer to pay again while a payment is on its way")
	}
}

func TestWebhookSignature(t *testing.T) {
	r := newRig(t)
	sub := r.subscribe("org1", 2)
	r.f.Set(sub, "status", "canceled")
	body := `{"type":"customer.subscription.updated","data":{"object":{"id":"` + sub + `"}}}`
	good := billingtest.Sign(body, billingtest.Secret, r.f.Now)
	for name, sig := range map[string]string{
		"none": "", "junk": "t=x,v1=zz", "wrong secret": billingtest.Sign(body, "other", r.f.Now),
		"old": billingtest.Sign(body, billingtest.Secret, r.f.Now.Add(-6*time.Minute)), "future": billingtest.Sign(body, billingtest.Secret, r.f.Now.Add(6*time.Minute)),
		"other body": billingtest.Sign(body+" ", billingtest.Secret, r.f.Now), "no sum": fmt.Sprintf("t=%d", r.f.Now.Unix()),
		"time changed": strings.Replace(good, fmt.Sprint(r.f.Now.Unix()), fmt.Sprint(r.f.Now.Unix()+1), 1),
	} {
		if c := billingtest.PostRaw(r.hook, body, sig); c != 400 {
			t.Errorf("%s: got %d", name, c)
		}
	}
	if r.status("org1", 2).State != "active" {
		t.Fatal("an unsigned message changed something")
	}
	rolled := strings.Replace(good, "v1=", "v1="+strings.Repeat("0", 64)+",v1=", 1) // while the secret is being changed
	if c := billingtest.PostRaw(r.hook, body, rolled); c != 200 || r.status("org1", 2).State != "lapsed" {
		t.Fatal(c)
	}
}

func TestWebhookTrouble(t *testing.T) {
	r := newRig(t)
	sub := r.subscribe("org1", 2)
	body := `{"type":"customer.subscription.updated","data":{"object":{"id":"` + sub + `"}}}`
	r.f.Down = true
	if c := billingtest.PostRaw(r.hook, body, billingtest.Sign(body, billingtest.Secret, r.f.Now)); c != 500 {
		t.Fatalf("Stripe must be asked to send it again, got %d", c)
	}
	r.f.Down = false
	r.f.Set(sub, "metadata", map[string]any{"org": "gone"})
	r.changed(sub) // an organisation that was deleted
	r.f.Set(sub, "metadata", map[string]any{})
	r.changed(sub) // not ours
	r.news("invoice.paid", "in_1")
	if r.st.m["org2"] != (billing.Account{}) {
		t.Fatal("another organisation changed")
	}
}

func TestVerifyPrice(t *testing.T) {
	r := newRig(t)
	if err := r.s.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.f.Amount = 2500
	if err := r.s.Verify(context.Background()); err == nil {
		t.Fatal("a different price must be noticed")
	}
}
