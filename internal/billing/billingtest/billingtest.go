// Package billingtest is a stand-in for Stripe, for tests. It follows the documented API for the calls billing makes.
package billingtest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gatehouse/internal/billing"
)

const (
	key    = "sk_test_x"
	Secret = "whsec_x"
)

// Start runs the stand-in until the test ends.
func Start(t testing.TB) *Stripe {
	f := &Stripe{t: t, Amount: billing.SeatUSD * 100, Now: time.Date(2030, 3, 1, 12, 0, 0, 0, time.UTC),
		subs: map[string]map[string]any{}, sessions: map[string]map[string]any{}, seen: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.Service = billing.New(billing.Config{SecretKey: key, WebhookSecret: Secret, PriceID: "price_team", APIBase: srv.URL,
		Now: func() time.Time { return f.Now }})
	return f
}

// Stripe follows the documented API for the few calls we make, and refuses parameters it does not know.
type Stripe struct {
	Service *billing.Service // set up to talk to this
	Now     time.Time        // what Service thinks the time is
	Amount  int              // the price in cents
	Down    bool             // answer everything with an error

	t        testing.TB
	mu       sync.Mutex
	n        int
	subs     map[string]map[string]any
	sessions map[string]map[string]any
	seen     map[string]bool
}

func (f *Stripe) id(prefix string) string { f.n++; return prefix + "_" + strconv.Itoa(f.n) }

func (f *Stripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error","code":"bad"}}`, msg)
	}
	if f.Down {
		fail(500, "down")
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Stripe-Version") == "" {
		fail(401, "Invalid API Key provided")
		return
	}
	if err := r.ParseForm(); err != nil {
		fail(400, err.Error())
		return
	}
	only := func(names ...string) bool {
		for k := range r.PostForm {
			if !slices.Contains(names, k) {
				f.t.Errorf("unknown parameter %q on %s", k, r.URL.Path)
				fail(400, "Received unknown parameter: "+k)
				return false
			}
		}
		return true
	}
	if r.Method == "POST" {
		k := r.Header.Get("Idempotency-Key")
		if k == "" || f.seen[k] {
			f.t.Errorf("missing or reused Idempotency-Key on %s", r.URL.Path)
		}
		f.seen[k] = true
	}
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	route := r.Method + " " + strings.Join(parts[1:min(len(parts), 3)], "/")
	switch {
	case strings.HasPrefix(route, "GET prices/"):
		send(map[string]any{"id": parts[2], "active": true, "currency": "usd", "unit_amount": f.Amount,
			"recurring": map[string]any{"interval": "month", "interval_count": 1}})
	case route == "POST customers":
		if only("email", "metadata[org]") {
			send(map[string]any{"id": f.id("cus")})
		}
	case route == "POST billing_portal/sessions":
		if only("customer", "return_url") {
			send(map[string]any{"url": "https://billing.example/p/" + r.PostForm.Get("customer")})
		}
	case r.Method == "POST" && len(parts) == 3 && parts[1] == "checkout":
		if !only("mode", "customer", "client_reference_id", "line_items[0][price]", "line_items[0][quantity]",
			"subscription_data[metadata][org]", "success_url", "cancel_url") {
			return
		}
		id := f.id("cs")
		f.sessions[id] = map[string]any{"id": id, "status": "open", "url": "https://checkout.example/" + id,
			"customer": r.PostForm.Get("customer"), "org": r.PostForm.Get("subscription_data[metadata][org]"),
			"quantity": r.PostForm.Get("line_items[0][quantity]")}
		send(f.sessions[id])
	case len(parts) >= 4 && parts[1] == "checkout":
		s := f.sessions[parts[3]]
		if len(parts) == 5 && parts[4] == "expire" {
			if s["status"] != "open" {
				fail(400, "Only Checkout Sessions with a status in [\"open\"] can be expired")
				return
			}
			s["status"] = "expired"
		}
		send(s)
	case len(parts) == 3 && parts[1] == "subscriptions":
		s := f.subs[parts[2]]
		if s == nil {
			fail(404, "No such subscription")
			return
		}
		if r.Method == "POST" {
			if !only("items[0][id]", "items[0][quantity]", "proration_behavior") {
				return
			}
			item := s["items"].(map[string]any)["data"].([]any)[0].(map[string]any)
			if item["id"] != r.PostForm.Get("items[0][id]") {
				fail(400, "Invalid subscription item")
				return
			}
			item["quantity"], _ = strconv.Atoi(r.PostForm.Get("items[0][quantity]"))
		}
		send(s)
	default:
		f.t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		fail(404, "Unrecognized request URL")
	}
}

// Pay does what a person does on the payment page at url, and returns the subscription. No news is sent yet.
func (f *Stripe) Pay(url string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	session := url[strings.LastIndex(url, "/")+1:]
	s := f.sessions[session]
	if s == nil || s["status"] != "open" {
		f.t.Fatalf("session %s cannot be paid: %v", session, s)
	}
	id := f.id("sub")
	q, _ := strconv.Atoi(s["quantity"].(string))
	f.subs[id] = map[string]any{"id": id, "customer": s["customer"], "status": "active", "cancel_at_period_end": false,
		"current_period_end": f.Now.AddDate(0, 1, 0).Unix(), "metadata": map[string]any{"org": s["org"]},
		"items": map[string]any{"data": []any{map[string]any{"id": f.id("si"), "quantity": q}}}}
	s["status"], s["subscription"] = "complete", id
	return id
}

// Set changes a field of a subscription, such as status or cancel_at_period_end.
func (f *Stripe) Set(sub, key string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[sub][key] = v
}

// Expired says whether a payment page was closed before it was paid.
func (f *Stripe) Expired(url string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[url[strings.LastIndex(url, "/")+1:]]["status"] == "expired"
}

// Sign makes the Stripe-Signature header.
func Sign(body, secret string, at time.Time) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", at.Unix(), body)
	return fmt.Sprintf("t=%d,v1=%s,v0=00", at.Unix(), hex.EncodeToString(mac.Sum(nil)))
}

// News posts a signed message about a subscription to a webhook handler and returns the answer's status.
func (f *Stripe) News(h http.Handler, kind, sub string) int {
	return f.Post(h, fmt.Sprintf(`{"type":%q,"data":{"object":{"id":%q,"subscription":%q}}}`, kind, sub, sub), Secret, f.Now)
}

// Post sends any body, signed with secret at a time.
func (f *Stripe) Post(h http.Handler, body, secret string, at time.Time) int {
	return PostRaw(h, body, Sign(body, secret, at))
}

// PostRaw sends any body with any signature header.
func PostRaw(h http.Handler, body, signature string) int {
	r := httptest.NewRequest("POST", "/api/billing/webhook", strings.NewReader(body))
	r.Header.Set("Stripe-Signature", signature)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}
