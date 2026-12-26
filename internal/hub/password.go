package hub

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gatehouse/internal/core"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

func (h *Hub) routesPasswords() {
	h.handle("POST /api/me/password", signed, (*call).passwordChange)
	if h.passkeys != nil {
		h.handle("POST /api/me/password/begin", signed, (*call).passwordKey)
	}
	h.handle("POST /api/members/{id}/reset", admin, (*call).resetNew)
	h.handle("GET /api/reset/{token}", open, (*call).resetLook)
	h.handle("POST /api/reset", open, (*call).resetUse)
	h.mux.HandleFunc("GET /reset", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/#/reset/"+url.PathEscape(r.URL.Query().Get("token")), http.StatusSeeOther)
	})
}

// setPassword replaces a password and, with it, everything that could have been got with the old one: other sign-ins,
// open reset links and notifications. Passkeys stay, and whoever is told about the change is told that too.
func setPassword(tx *sql.Tx, userID, pass, keep string) (passkeys int, err error) {
	if _, err := tx.Exec(`update users set pass=? where id=?`, pass, userID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`delete from sessions where user=? and hash!=?`, userID, keep); err != nil {
		return 0, err
	}
	for _, q := range []string{`delete from resets where user=?`, `delete from push where user=?`} {
		if _, err := tx.Exec(q, userID); err != nil {
			return 0, err
		}
	}
	err = tx.QueryRow(`select count(*) from passkeys where user=?`, userID).Scan(&passkeys)
	return passkeys, err
}

func keysStay(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(". Passkeys were not removed: %d still work", n)
}

// noteEverywhere writes something about a person into the record of every organisation they are in.
func (h *Hub) noteEverywhere(ctx context.Context, userID string, who core.Actor, text string) {
	var ids []string
	err := rows(ctx, h.db.r, func(rs *sql.Rows) error {
		var id string
		err := rs.Scan(&id)
		ids = append(ids, id)
		return err
	}, `select org from members where user=?`, userID)
	for _, id := range ids {
		o, release, e := h.org(id)
		if e == nil {
			e = o.write(ctx, func(t *tx) error { return t.record(who, "password", nil, text, "") })
			release()
		}
		err = errors.Join(err, e)
	}
	if err != nil {
		h.c.Log.Error("recording a password change", "err", err)
	}
}

func (c *call) passwordKey() (any, error) {
	u, err := c.h.db.keyUser(c.r.Context(), c.user.ID)
	if err != nil {
		return nil, err
	}
	if len(u.creds) == 0 {
		return nil, fail(409, "no_passkey", "You have no passkey. Use your current password instead.")
	}
	opts, d, err := c.h.passkeys.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, err
	}
	return opts, c.challenge("password "+c.sess.Hash, d)
}

func (c *call) passwordChange() (any, error) {
	var in struct {
		Password, Old string
		Passkey       json.RawMessage
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if err := goodPassword(in.Password); err != nil {
		return nil, err
	}
	ctx, key := c.r.Context(), "password "+c.user.ID
	if !c.h.limits.take(key, 10, 15*time.Minute) {
		return nil, tooMany
	}
	var stored string
	if err := c.h.db.r.QueryRowContext(ctx, `select pass from users where id=?`, c.user.ID).Scan(&stored); err != nil {
		return nil, err
	}
	how := "with the old one"
	if len(in.Passkey) > 0 && string(in.Passkey) != "null" {
		if err := c.checkKey("password "+c.sess.Hash, in.Passkey); err != nil {
			return nil, err
		}
		how = "with a passkey"
	} else {
		ok := false
		if len(in.Old) <= 1000 {
			var err error
			if ok, err = c.h.checkPassword(ctx, in.Old, stored); err != nil {
				return nil, err
			}
		}
		if !ok {
			return nil, fail(403, "bad_password", "That is not your current password.")
		}
	}
	c.h.limits.giveBack(key)
	pass, err := c.h.hashPassword(ctx, in.Password)
	if err != nil {
		return nil, err
	}
	var keys int
	err = c.h.db.tx(ctx, func(tx *sql.Tx) (err error) {
		// Somebody may have reset it a moment ago to lock out exactly this browser.
		var n int
		err = tx.QueryRow(`select count(*) from sessions s join users u on u.id=s.user where s.hash=? and u.pass=?`, c.sess.Hash, stored).Scan(&n)
		if err == nil && n == 0 {
			err = fail(409, "changed", "Your password was changed somewhere else just now. Please sign in again.")
		}
		if err == nil {
			keys, err = setPassword(tx, c.user.ID, pass, c.sess.Hash)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	c.h.kick("", func(s *sub) bool { return s.user == c.user.ID && s.sess != c.sess.Hash })
	c.h.noteEverywhere(ctx, c.user.ID, c.actor(), "changed their password "+how+keysStay(keys))
	return map[string]any{"ok": true, "passkeys": keys}, nil
}

// ---- One-time links for somebody who forgot theirs ----

const resetLife = time.Hour

// mayReset is whether one member may make a reset link for another. Someone who is also in another organisation is out of
// reach: their account opens that one too, so only whoever runs the hub can help them.
func mayReset(mine, theirs string, elsewhere int, self bool) bool {
	return !self && elsewhere == 0 && roles[mine] >= admin && (theirs != "owner" || mine == "owner")
}

const elsewhereCount = `(select count(*) from members x where x.user=m.user and x.org!=m.org)`

func newReset(tx *sql.Tx, userID, org, by string) (token string, err error) {
	token = rand.Text() + rand.Text()
	_, err = tx.Exec(`insert into resets values(?,?,?,?,?) on conflict(user) do update set hash=excluded.hash, org=excluded.org, by=excluded.by, expires=excluded.expires`,
		userID, hash(token), org, by, time.Now().Add(resetLife).Unix())
	return token, err
}

// ResetPassword makes a one-time link token (for /reset?token=) for anybody with an account here. It is for whoever can
// use the hub's own machine; nothing on the web calls it.
func (h *Hub) ResetPassword(ctx context.Context, email string) (token string, err error) {
	if h.local() {
		return "", errors.New("a board on one machine has no passwords. Run `gatehouse up` for a fresh link")
	}
	email = strings.ToLower(strings.TrimSpace(email))
	var id, name string
	err = h.db.tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow(`select id, name from users where email=?`, email).Scan(&id, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("nobody here has an account with the email %q", clean(email, 254))
		}
		if err == nil {
			token, err = newReset(tx, id, "", "")
		}
		return err
	})
	if err != nil {
		return "", err
	}
	h.noteEverywhere(ctx, id, core.Actor{Type: "system", ID: "hub", Name: "The hub"},
		fmt.Sprintf("made a password reset link for %s (%s), asked for on the hub's own machine", name, email))
	return token, nil
}

func (c *call) resetNew() (any, error) {
	var token string
	var who user
	err := c.h.db.tx(c.r.Context(), func(tx *sql.Tx) error {
		u, role, err := c.target(tx)
		if err != nil {
			return err
		}
		who = u
		var elsewhere int
		if err := tx.QueryRow(`select `+elsewhereCount+` from members m where m.org=? and m.user=?`, c.mem.Org, u.ID).Scan(&elsewhere); err != nil {
			return err
		}
		if !mayReset(c.mem.Role, role, elsewhere, u.ID == c.user.ID) {
			switch {
			case u.ID == c.user.ID:
				return fail(403, "self", "To change your own password, use your settings. If you forgot it, ask another admin.")
			case elsewhere > 0:
				return fail(403, "elsewhere", "%s also belongs to another organisation, so only whoever runs this hub can make a reset link for them.", u.Name)
			}
			return fail(403, "role", "Only an owner can do that.")
		}
		token, err = newReset(tx, u.ID, c.mem.Org, c.user.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"link": c.h.origin + "/reset?token=" + token, "expires_at": time.Now().Add(resetLife).UTC()},
		c.note("password", fmt.Sprintf("made a password reset link for %s (%s)", who.Name, who.Email))
}

type reset struct {
	user
	org, by string
	keys    int
}

var badReset = fail(410, "bad_reset", "This link was already used, was replaced by a newer one, or is older than an hour. Ask for a new one.")

// findReset also checks that whoever made the link could still make it now.
func findReset(q rowQuery, token string) (r reset, err error) {
	var by string
	err = q.QueryRow(`select u.id, u.name, u.email, r.org, r.by, (select count(*) from passkeys k where k.user=u.id) from resets r join users u on u.id=r.user
		where r.hash=? and r.expires>?`, hash(token), now()).Scan(&r.ID, &r.Name, &r.Email, &r.org, &by, &r.keys)
	if err == nil && r.org != "" {
		var mine, theirs string
		var elsewhere int
		err = q.QueryRow(`select b.role, u.name, m.role, `+elsewhereCount+` from members m join members b on b.org=m.org and b.user=? join users u on u.id=b.user
			where m.org=? and m.user=?`, by, r.org, r.ID).Scan(&mine, &r.by, &theirs, &elsewhere)
		if err == nil && !mayReset(mine, theirs, elsewhere, by == r.ID) {
			err = badReset
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = badReset
	}
	return r, err
}

func (c *call) resetLook() (any, error) {
	if !c.h.limits.take("reset "+c.ip(), 60, 10*time.Minute) {
		return nil, tooMany
	}
	r, err := findReset(c.h.db.r, c.r.PathValue("token"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"email": r.Email, "name": r.Name, "passkeys": r.keys}, nil
}

func (c *call) resetUse() (any, error) {
	var in struct{ Token, Password string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if !c.h.limits.take("reset "+c.ip(), 60, 10*time.Minute) {
		return nil, tooMany
	}
	if _, err := findReset(c.h.db.r, in.Token); err != nil {
		return nil, err
	}
	if err := goodPassword(in.Password); err != nil {
		return nil, err
	}
	pass, err := c.h.hashPassword(c.r.Context(), in.Password)
	if err != nil {
		return nil, err
	}
	var r reset
	_, err = c.begin(func(tx *sql.Tx) (string, error) {
		if r, err = findReset(tx, in.Token); err != nil { // again, now that nobody else can use it
			return "", err
		}
		r.keys, err = setPassword(tx, r.ID, pass, "")
		return r.ID, err
	})
	if err != nil {
		return nil, err
	}
	c.h.kick("", func(s *sub) bool { return s.user == r.ID })
	from := "made on the hub's own machine"
	if r.org != "" {
		from = "made by " + r.by
	}
	c.h.noteEverywhere(c.r.Context(), r.ID, core.Actor{Type: "user", ID: r.ID, Name: r.Name}, "set a new password with a reset link "+from+keysStay(r.keys))
	return map[string]any{"ok": true, "passkeys": r.keys}, nil
}
