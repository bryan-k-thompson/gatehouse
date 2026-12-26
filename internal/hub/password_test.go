package hub

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

const oldPass, newPass = "a long password", "quite another one"

func (w *world) signsIn(name, pass string) bool {
	s, _ := w.person().do("POST", "/api/login", map[string]any{"email": name + "@x.test", "password": pass})
	return s == 200
}

func (p *person) said(words string) bool {
	for _, e := range p.ok("GET", "/api/record", nil)["entries"].([]any) {
		if strings.Contains(e.(map[string]any)["text"].(string), words) {
			return true
		}
	}
	return false
}

func (p *person) signedOut() {
	p.w.t.Helper()
	p.no(401, "signed_out", "GET", "/api/me", nil)
}

func TestChangeMyPassword(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.URL = strings.Replace(c.URL, "127.0.0.1", "localhost", 1) })
	w.url = w.c.URL
	ann := w.signup("ann")
	bob := ann.hire("bob", "member")
	other := w.person()
	other.login("ann")
	live, _ := other.watch("")
	ann.no(403, "bad_password", "POST", "/api/me/password", map[string]any{"password": newPass, "old": "not it at all"})
	ann.no(403, "bad_password", "POST", "/api/me/password", map[string]any{"password": newPass})
	ann.no(400, "weak_password", "POST", "/api/me/password", map[string]any{"password": "short", "old": oldPass})
	ann.no(409, "no_passkey", "POST", "/api/me/password/begin", nil)
	other.ok("GET", "/api/me", nil)
	_, err := w.h.db.w.Exec(`insert into push values('https://push.test/1',?,'{}')`, ann.me())
	must(t, err)

	link, err := w.h.ResetPassword(t.Context(), "ann@x.test")
	must(t, err)
	ann.ok("POST", "/api/me/password", map[string]any{"password": newPass, "old": oldPass})
	ann.ok("GET", "/api/me", nil)
	bob.ok("GET", "/api/me", nil)
	other.signedOut()
	for open := true; open; {
		select {
		case _, open = <-live:
		case <-time.After(5 * time.Second):
			t.Fatal("a stream outlived the password it was opened with")
		}
	}
	if w.signsIn("ann", oldPass) || !w.signsIn("ann", newPass) {
		t.Error("the old password works, or the new one does not")
	}
	w.person().no(410, "bad_reset", "GET", "/api/reset/"+link, nil)
	var n int
	if must(t, w.h.db.r.QueryRow(`select count(*) from push`).Scan(&n)); n != 0 {
		t.Error("another browser still gets notifications")
	}
	if !ann.said("changed their password with the old one") {
		t.Error("not in the record")
	}

	// With a passkey instead, and only one used for this.
	key := ann.addPasskey()
	bobs := bob.addPasskey()
	body := func(k *authenticator, begin string, flags byte) map[string]any {
		return map[string]any{"password": oldPass, "passkey": k.sign(challengeOf(ann.ok("POST", begin, nil)), flags)}
	}
	ann.no(400, "passkey_failed", "POST", "/api/me/password", body(key, "/api/passkeys/login/begin", 5))
	ann.no(400, "passkey_failed", "POST", "/api/me/password", body(bobs, "/api/me/password/begin", 5))
	ann.no(400, "passkey_failed", "POST", "/api/me/password", body(key, "/api/me/password/begin", 1))
	good := body(key, "/api/me/password/begin", 5)
	if out := ann.ok("POST", "/api/me/password", good); out["passkeys"] != 1.0 {
		t.Errorf("the passkey that still works is not mentioned: %v", out)
	}
	ann.no(400, "passkey_failed", "POST", "/api/me/password", good)
	if !ann.said("with a passkey. Passkeys were not removed: 1 still work") {
		t.Error("not in the record")
	}
	for range 12 {
		ann.do("POST", "/api/me/password", map[string]any{"password": newPass, "old": "a wrong guess"})
	}
	ann.no(429, "slow_down", "POST", "/api/me/password", map[string]any{"password": newPass, "old": oldPass})
}

func (p *person) resetLink(who string) string {
	p.w.t.Helper()
	link := p.ok("POST", "/api/members/"+who+"/reset", nil)["link"].(string)
	_, token, ok := strings.Cut(link, p.w.url+"/reset?token=")
	if !ok {
		p.w.t.Fatal(link)
	}
	return token
}

func (p *person) canReset(who string) bool {
	for _, m := range p.ok("GET", "/api/members", nil)["members"].([]any) {
		if m := m.(map[string]any); m["id"] == who {
			return m["can_reset"].(bool)
		}
	}
	return false
}

func TestResetLinks(t *testing.T) {
	w := newWorld(t)
	ann, eve := w.signup("ann"), w.signup("eve")
	adam, bob, carl := ann.hire("adam", "admin"), ann.hire("bob", "member"), ann.hire("carl", "member")
	use := func(token string) map[string]any { return map[string]any{"token": token, "password": newPass} }

	// Who may.
	path := func(p *person) string { return "/api/members/" + p.me() + "/reset" }
	bob.no(403, "role", "POST", path(carl), nil)
	adam.no(403, "role", "POST", path(ann), nil)
	adam.no(403, "self", "POST", path(adam), nil)
	eve.no(404, "not_found", "POST", path(bob), nil)
	if bob.canReset(carl.me()) || adam.canReset(ann.me()) || adam.canReset(adam.me()) || !adam.canReset(bob.me()) || !ann.canReset(adam.me()) {
		t.Error("can_reset does not say who may")
	}

	// Once, and everybody who was signed in as bob is out.
	first, token := adam.resetLink(bob.me()), adam.resetLink(bob.me())
	p := w.person()
	p.no(410, "bad_reset", "POST", "/api/reset", use(first))
	if out := p.ok("GET", "/api/reset/"+token, nil); out["email"] != "bob@x.test" {
		t.Error(out)
	}
	p.no(400, "weak_password", "POST", "/api/reset", map[string]any{"token": token, "password": "short"})
	p.ok("POST", "/api/reset", use(token))
	if p.ok("GET", "/api/me", nil)["user"].(map[string]any)["email"] != "bob@x.test" {
		t.Error("signed in as somebody else")
	}
	bob.signedOut()
	w.person().no(410, "bad_reset", "POST", "/api/reset", use(token))
	if w.signsIn("bob", oldPass) || !w.signsIn("bob", newPass) {
		t.Error("the old password works, or the new one does not")
	}
	if !ann.said("made a password reset link for bob (bob@x.test)") || !ann.said("set a new password with a reset link made by adam") {
		t.Error("not in the record")
	}

	// An account that opens another organisation too is out of reach, also when that happened after the link was made.
	token = adam.resetLink(carl.me())
	carl.ok("POST", "/api/orgs", map[string]any{"name": "carl's own"})
	w.person().no(410, "bad_reset", "GET", "/api/reset/"+token, nil)
	w.person().no(410, "bad_reset", "POST", "/api/reset", use(token))
	ann.no(403, "elsewhere", "POST", path(carl), nil)
	if ann.canReset(carl.me()) {
		t.Error("can_reset for somebody in another organisation")
	}
	if !w.signsIn("carl", oldPass) {
		t.Error("carl's password changed")
	}
	// Whoever runs the hub can, and both organisations' records say so.
	token, err := w.h.ResetPassword(t.Context(), " Carl@x.test ")
	must(t, err)
	c := w.person()
	c.ok("POST", "/api/reset", use(token))
	carl.signedOut()
	c.org = c.ok("GET", "/api/me", nil)["orgs"].([]any)[1].(map[string]any)["id"].(string)
	for _, p := range []*person{ann, c} {
		if !p.said("set a new password with a reset link made on the hub's own machine") {
			t.Error("not in the record")
		}
	}
	if _, err := w.h.ResetPassword(t.Context(), "nobody@x.test"); err == nil {
		t.Error("a link for nobody")
	}

	// A link is worth no more than its maker, and no longer than an hour.
	dora := ann.hire("dora", "member")
	token = adam.resetLink(dora.me())
	ann.ok("PATCH", "/api/members/"+adam.me(), map[string]any{"role": "member"})
	w.person().no(410, "bad_reset", "POST", "/api/reset", use(token))
	token = ann.resetLink(dora.me())
	_, err = w.h.db.w.Exec(`update resets set expires=expires-3601`)
	must(t, err)
	w.person().no(410, "bad_reset", "POST", "/api/reset", use(token))
	dora.ok("GET", "/api/me", nil)
}

// Whoever is half-way through the door with the old password when it changes does not get in.
func TestPasswordChangesMeanwhile(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	late := w.person()
	token, err := w.h.ResetPassword(t.Context(), "ann@x.test")
	must(t, err)
	fresh, err := w.h.hashPassword(t.Context(), newPass)
	must(t, err)
	for range cap(w.h.hashing) { // every check of a password waits now
		w.h.hashing <- struct{}{}
	}
	got := make(chan int, 2)
	go func() {
		s, _ := late.raw("POST", "/api/login", map[string]any{"email": "ann@x.test", "password": oldPass})
		got <- s
	}()
	go func() {
		s, _ := ann.raw("POST", "/api/me/password", map[string]any{"password": "chosen by a thief", "old": oldPass})
		got <- s
	}()
	time.Sleep(300 * time.Millisecond)
	must(t, w.h.db.tx(t.Context(), func(tx *sql.Tx) error {
		r, err := findReset(tx, token)
		if err == nil {
			_, err = setPassword(tx, r.ID, fresh, "")
		}
		return err
	}))
	for range cap(w.h.hashing) {
		<-w.h.hashing
	}
	for range 2 {
		if s := <-got; s == 200 {
			t.Error("got in with a password that was no longer right")
		}
	}
	if !w.signsIn("ann", newPass) {
		t.Error("the new password was overwritten")
	}
}
