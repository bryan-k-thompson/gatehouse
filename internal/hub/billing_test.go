package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/billing"
	"gatehouse/internal/billing/billingtest"
	"gatehouse/internal/core"
)

// A team that stops paying keeps everything it has. Only new tasks and new people wait.
func TestUnpaidTeamKeepsItsData(t *testing.T) {
	pay := billingtest.Start(t)
	pay.Now = time.Now()
	w := newWorld(t, func(c *Config) { c.Billing = pay.Service })
	news := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r.Host = strings.TrimPrefix(w.url, "http://")
		w.h.Handler().ServeHTTP(rw, r)
	})
	ann := w.signup("ann")
	bob, vic := ann.hire("bob", "admin"), ann.hire("vic", "viewer")
	eve := w.signup("eve")
	b := ann.box()
	ready, asks := ann.start(), ann.start()
	b.ready(ready, "h")
	b.send(b.event(asks, core.TaskState, core.StateChange{State: core.Waiting}), b.event(asks, core.AskOpened, core.Ask{ID: "q", Kind: "question", Title: "?"}))
	bill := func() map[string]any { t.Helper(); return ann.ok("GET", "/api/billing", nil) }
	if v := bill(); v["state"] != "trial" || v["seats_used"] != 2.0 {
		t.Errorf("at the start: %v", v)
	}
	bob.no(403, "role", "POST", "/api/billing/checkout", nil)
	bob.no(403, "role", "POST", "/api/billing/portal", nil)
	eve.org = ann.myOrg()
	eve.no(403, "not_member", "POST", "/api/billing/checkout", nil)
	eve.no(403, "not_member", "GET", "/api/billing", nil)
	eve.org = ""

	sub := pay.Pay(ann.ok("POST", "/api/billing/checkout", nil)["url"].(string))
	if s := pay.News(news, "checkout.session.completed", sub); s != 200 {
		t.Fatalf("news: %d", s)
	}
	if v := bill(); v["state"] != "active" || v["seats"] != 2.0 {
		t.Errorf("paid: %v", v)
	}
	if v := eve.ok("GET", "/api/billing", nil); v["state"] == "active" {
		t.Error("somebody else's payment counts for eve")
	}
	if s := billingtest.PostRaw(news, `{"type":"customer.subscription.deleted"}`, "t=1,v1=00"); s == 200 {
		t.Error("unsigned news was believed")
	}
	// People come and go: the payment service hears the new number.
	carl := ann.hire("carl", "member")
	seats := func(want float64) {
		t.Helper()
		for range 100 {
			if bill()["seats"] == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("paying for %v people, want %v", bill()["seats"], want)
	}
	seats(3)
	ann.ok("DELETE", "/api/members/"+carl.me(), nil)
	seats(2)

	for _, end := range []string{"past_due", "canceled"} {
		pay.Set(sub, "status", end)
		if s := pay.News(news, "customer.subscription.updated", sub); s != 200 {
			t.Fatalf("news: %d", s)
		}
		_, err := w.h.db.w.Exec(`update orgs set created=?`, pay.Now.AddDate(0, 0, -3*billing.TrialDays).Unix())
		must(t, err)
		pay.Now = pay.Now.AddDate(0, 0, billing.GraceDays+1)
		if v := bill(); v["state"] != "lapsed" {
			t.Fatalf("%s: %v", end, v)
		}
		ann.no(402, "plan", "POST", "/api/tasks", map[string]any{"project": "p1", "prompt": "x", "agent": "demo"})
		ann.no(402, "plan", "POST", "/api/invites", map[string]any{"email": "d@x.test"})
		for _, p := range []*person{ann, bob, vic} {
			for _, path := range []string{"/api/me", "/api/state", "/api/tasks", "/api/tasks/" + ready, "/api/record", "/api/record.csv", "/api/history", "/api/members", "/api/org", "/api/projects", "/api/runners"} {
				if s, out := p.raw("GET", path, nil); s != 200 {
					t.Errorf("%s: %s: %d %s", end, path, s, out)
				}
			}
		}
		in := w.person()
		in.login("bob")
		live, stop := in.watch("")
		b.send(b.event(asks, core.AgentText, core.TextData{Text: "still here"}))
		next(t, live, func(c change) bool { return c.Event.Kind == core.AgentText })
		stop()
		if b.send() != b.seq {
			t.Error("the machine's news is refused")
		}
		ann.ok("POST", "/api/tasks/"+asks+"/message", map[string]any{"text": "go on"})
		ann.ok("POST", "/api/invites", map[string]any{"email": end + "@x.test", "role": "viewer"})
	}
	ann.ok("POST", "/api/asks/q", map[string]any{"text": "yes"})
	bob.ok("POST", "/api/tasks/"+ready+"/approve", map[string]any{"head": "h"})
	ann.ok("DELETE", "/api/members/"+vic.me(), nil)
	pay.Down = true
	ann.no(502, "payments", "POST", "/api/billing/checkout", nil)
	ann.ok("GET", "/api/state", nil)
	pay.Down = false
	ann.ok("DELETE", "/api/members/"+bob.me(), nil) // down to one person, who is always free
	ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "prompt": "x", "agent": "demo"})
}
