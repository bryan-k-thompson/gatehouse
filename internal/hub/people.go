package hub

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"gatehouse/internal/billing"
	"gatehouse/internal/core"

	"golang.org/x/crypto/argon2"
)

func (h *Hub) routesPeople() {
	h.handle("GET /api/me", signed, (*call).me)
	h.handle("POST /api/logout", open, (*call).logout)
	h.mux.HandleFunc("GET /open", h.openLink)
	h.mux.HandleFunc("GET /invite", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/#/invite/"+url.PathEscape(r.URL.Query().Get("token")), http.StatusSeeOther)
	})
	h.handle("GET /api/org", viewer, (*call).orgGet)
	h.handle("PATCH /api/org", admin, (*call).orgPatch)
	h.handle("POST /api/org/tidy", owner, (*call).tidy)
	if h.local() {
		return // one person: no accounts, teams or payments
	}
	h.handle("POST /api/signup", open, (*call).signup)
	h.mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/#/setup/"+url.PathEscape(r.URL.Query().Get("token")), http.StatusSeeOther)
	})
	h.mux.HandleFunc("GET /plan", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/#/plan", http.StatusSeeOther) })
	h.handle("POST /api/login", open, (*call).login)
	h.routesPasswords()
	h.handle("POST /api/orgs", signed, (*call).orgNew)
	h.handle("GET /api/members", viewer, (*call).members)
	h.handle("PATCH /api/members/{id}", admin, (*call).memberRole)
	h.handle("DELETE /api/members/{id}", viewer, (*call).memberRemove)
	h.handle("POST /api/invites", admin, (*call).inviteNew)
	h.handle("DELETE /api/invites/{id}", admin, (*call).inviteDelete)
	h.handle("GET /api/invites/{token}", open, (*call).inviteLook)
	h.handle("POST /api/invites/accept", open, (*call).inviteAccept)
	h.handle("GET /api/billing", viewer, func(c *call) (any, error) { return c.billing(c.r.Context()) })
	h.handleWaiting("POST /api/billing/checkout", owner, (*call).checkout)
	h.handleWaiting("POST /api/billing/portal", owner, (*call).portal)
	if h.c.Billing.Enabled() {
		h.mux.Handle("POST /api/billing/webhook", h.c.Billing.Webhook(billingStore{h.db}))
	}
}

// ---- Passwords ----

const (
	argonTime, argonMemory, argonThreads = 2, 46 * 1024, 1
	minPassword                          = 10
)

func (h *Hub) derive(ctx context.Context, password string, salt []byte) ([]byte, error) {
	select {
	case h.hashing <- struct{}{}:
		defer func() { <-h.hashing }()
		return argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, 32), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (h *Hub) hashPassword(ctx context.Context, password string) (string, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	k, err := h.derive(ctx, password, salt)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads, enc.EncodeToString(salt), enc.EncodeToString(k)), err
}

// checkPassword takes the same time whether or not there is such an account.
func (h *Hub) checkPassword(ctx context.Context, password, stored string) (bool, error) {
	parts := strings.Split(stored, "$")
	salt, want := make([]byte, 16), []byte(nil)
	if len(parts) == 6 {
		salt, _ = base64.RawStdEncoding.DecodeString(parts[4])
		want, _ = base64.RawStdEncoding.DecodeString(parts[5])
	}
	got, err := h.derive(ctx, password, salt)
	return len(want) > 0 && subtle.ConstantTimeCompare(got, want) == 1, err
}

func goodPassword(p string) error {
	if len([]rune(p)) < minPassword {
		return fail(400, "weak_password", "Please choose a password of at least %d characters. A few random words work well.", minPassword)
	}
	if len(p) > 1000 {
		return fail(400, "weak_password", "That password is too long.")
	}
	return nil
}

func goodEmail(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || len(s) > 254 {
		return "", fail(400, "bad_email", "That does not look like an email address.")
	}
	return s, nil
}

// ---- Signing in ----

// front is what the page needs to show the right door when nobody is signed in.
func (h *Hub) front(ctx context.Context) map[string]any {
	signup := "open"
	if !h.c.OpenSignup {
		signup = "invite"
		var n int
		if h.db.r.QueryRowContext(ctx, `select count(*) from users`).Scan(&n) == nil && n == 0 && !h.local() {
			signup = "setup"
		}
	}
	return map[string]any{"mode": h.c.Mode, "signup": signup, "features": h.features()}
}

func (h *Hub) features() map[string]bool {
	return map[string]bool{"passkeys": h.passkeys != nil, "push": true, "payments": h.c.Billing.Enabled()}
}

func (c *call) setCookie(name, value string, life time.Duration) {
	http.SetCookie(c.w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: c.h.secure, SameSite: http.SameSiteLaxMode, MaxAge: int(life.Seconds())})
}

func (c *call) oldToken() string {
	k, err := c.r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return k.Value
}

// begin signs userID in on this browser. Extra work can share the transaction.
func (c *call) begin(also func(*sql.Tx) (userID string, err error)) (any, error) {
	ctx := c.r.Context()
	var token string
	err := c.h.db.tx(ctx, func(tx *sql.Tx) error {
		id, err := also(tx)
		if err != nil {
			return err
		}
		token, err = newSession(ctx, tx, id, "", c.oldToken())
		return err
	})
	if err != nil {
		return nil, err
	}
	c.setCookie(cookieName, token, sessionLife)
	return map[string]any{"ok": true}, nil
}

func (c *call) signup() (any, error) {
	var in struct {
		Name, Email, Password string
		OrgName               string `json:"org_name"`
		Setup                 string // from the link that `gatehouse serve` prints, for the first person on an invite-only hub
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	ctx := c.r.Context()
	switch c.h.front(ctx)["signup"] {
	case "invite":
		return nil, inviteOnly
	case "setup":
		if !c.h.setupFits(c.h.db.r, in.Setup) {
			return nil, needSetup
		}
	}
	email, err := goodEmail(in.Email)
	if err != nil {
		return nil, err
	}
	name, orgName := clean(in.Name, 80), clean(in.OrgName, 80)
	if name == "" {
		return nil, fail(400, "no_name", "Please give your name.")
	}
	if orgName == "" {
		orgName = name + "'s team"
	}
	if err := goodPassword(in.Password); err != nil {
		return nil, err
	}
	if !c.h.limits.take("signup "+c.ip(), 200, time.Hour) {
		return nil, tooMany
	}
	pass, err := c.h.hashPassword(ctx, in.Password)
	if err != nil {
		return nil, err
	}
	return c.begin(func(tx *sql.Tx) (string, error) {
		var n int
		if err := tx.QueryRow(`select count(*) from users`).Scan(&n); err != nil {
			return "", err
		}
		if !c.h.c.OpenSignup { // again, now that nobody else can use the link
			if n > 0 {
				return "", inviteOnly
			}
			if !c.h.setupFits(tx, in.Setup) {
				return "", needSetup
			}
			if _, err := tx.Exec(`delete from meta where k='setup'`); err != nil {
				return "", err
			}
		}
		id, err := addUser(tx, name, email, pass)
		if err != nil {
			return "", err
		}
		_, err = createOrg(ctx, tx, orgName, id)
		return id, err
	})
}

var (
	inviteOnly = fail(403, "invite_only", "This hub is by invitation. Ask an admin there for an invite link.")
	needSetup  = fail(403, "setup", "This hub is new and nobody owns it yet. Open the setup link that `gatehouse serve` printed when it started; a restart prints a new one.")
)

type rowQuery interface {
	QueryRow(string, ...any) *sql.Row
}

func (h *Hub) setupFits(q rowQuery, token string) bool {
	var want string
	return q.QueryRow(`select v from meta where k='setup'`).Scan(&want) == nil && sameHash(token, want)
}

// SetupToken makes the one link with which an invite-only hub that nobody owns yet can be claimed, and voids any earlier
// one. It is "" when there is nothing to claim.
func (h *Hub) SetupToken(ctx context.Context) (token string, err error) {
	if h.local() || h.c.OpenSignup {
		return "", nil
	}
	err = h.db.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`select count(*) from users`).Scan(&n); err != nil || n > 0 {
			return err
		}
		token = rand.Text() + rand.Text()
		_, err := tx.Exec(`insert into meta values('setup',?) on conflict(k) do update set v=excluded.v`, hash(token))
		return err
	})
	return token, err
}

func addUser(tx *sql.Tx, name, email, pass string) (string, error) {
	id := newID("u_")
	r, err := tx.Exec(`insert into users values(?,?,?,?,?) on conflict do nothing`, id, name, email, pass, now())
	if err != nil {
		return "", err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return "", fail(409, "email_taken", "There is already an account with that email. Sign in instead.")
	}
	return id, nil
}

var (
	tooMany  = fail(429, "slow_down", "Too many tries. Please wait a few minutes and try again.")
	badLogin = fail(401, "bad_login", "That email and password do not match.")
)

func (c *call) login() (any, error) {
	var in struct{ Email, Password string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if len(email) > 254 || len(in.Password) > 1000 {
		return nil, badLogin
	}
	// Counted before the check, so that many tries at once do not slip through; given back when it was right.
	keys := []limit{{"login " + c.ip(), 60, 15 * time.Minute}, {"login " + c.ip() + " " + email, 10, 15 * time.Minute}, {"login @" + email, 100, time.Hour}}
	for _, k := range keys {
		if !c.h.limits.take(k.key, k.n, k.per) {
			return nil, tooMany
		}
	}
	var id, pass string
	ctx := c.r.Context()
	err := c.h.db.r.QueryRowContext(ctx, `select id, pass from users where email=?`, email).Scan(&id, &pass)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	ok, err := c.h.checkPassword(ctx, in.Password, pass)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, badLogin
	}
	for _, k := range keys {
		c.h.limits.giveBack(k.key)
	}
	return c.begin(func(tx *sql.Tx) (string, error) {
		var n int
		err := tx.QueryRow(`select count(*) from users where id=? and pass=?`, id, pass).Scan(&n)
		if err == nil && n == 0 { // it was changed while we checked the old one
			err = badLogin
		}
		return id, err
	})
}

func (c *call) logout() (any, error) {
	if c.h.local() {
		if err := c.signIn(); err != nil {
			return nil, err
		}
	}
	if t := c.oldToken(); t != "" {
		if _, err := c.h.db.w.ExecContext(c.r.Context(), `delete from sessions where hash=?`, hash(t)); err != nil {
			return nil, err
		}
		c.h.kick("", func(s *sub) bool { return s.sess == hash(t) })
	}
	c.setCookie(cookieName, "", -time.Second)
	return map[string]any{"ok": true}, nil
}

func (c *call) me() (any, error) {
	ctx, h := c.r.Context(), c.h
	type mine struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Role string `json:"role"`
	}
	orgs := []mine{}
	err := rows(ctx, h.db.r, func(rs *sql.Rows) error {
		var m mine
		err := rs.Scan(&m.ID, &m.Name, &m.Role)
		orgs = append(orgs, m)
		return err
	}, `select o.id, o.name, m.role from members m join orgs o on o.id=m.org where m.user=? order by m.joined, m.org`, c.user.ID)
	if err != nil {
		return nil, err
	}
	var keys int
	if err := h.db.r.QueryRowContext(ctx, `select count(*) from passkeys where user=?`, c.user.ID).Scan(&keys); err != nil {
		return nil, err
	}
	out := map[string]any{"user": map[string]any{"id": c.user.ID, "name": c.user.Name, "email": c.user.Email, "passkeys": keys},
		"orgs": orgs, "mode": h.c.Mode, "features": h.features(), "version": h.c.Version, "org": nil, "role": "", "plan": "free"}
	c.mem, err = h.db.membership(ctx, c.user.ID, c.r.Header.Get("X-Org"))
	var f *Fail
	if errors.As(err, &f) && f.Code == "no_org" {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	st, err := c.billing(ctx)
	if err != nil {
		return nil, err
	}
	out["org"], out["role"], out["plan"] = c.orgView(), c.mem.Role, st.Plan
	return out, nil
}

// ---- The one-time link of `gatehouse up` ----

func (h *Hub) needLocal() error {
	if !h.local() {
		return errors.New("only a hub on one machine has local sign-in")
	}
	return nil
}

// localOwner makes the one person and their one organisation the first time.
func (h *Hub) localOwner(ctx context.Context, tx *sql.Tx) (userID, orgID string, err error) {
	err = tx.QueryRow(`select m.user, m.org from members m limit 1`).Scan(&userID, &orgID)
	if !errors.Is(err, sql.ErrNoRows) {
		return userID, orgID, err
	}
	if userID, err = addUser(tx, "You", "you@this-machine", "none"); err != nil {
		return "", "", err
	}
	orgID, err = createOrg(ctx, tx, "This machine", userID)
	return userID, orgID, err
}

// LocalToken makes a sign-in token for GET /open?token=, good once and for 10 minutes. Only a hub on one machine has it.
func (h *Hub) LocalToken(ctx context.Context) (string, error) {
	if err := h.needLocal(); err != nil {
		return "", err
	}
	token := rand.Text() + rand.Text()
	return token, h.db.tx(ctx, func(tx *sql.Tx) error {
		if _, _, err := h.localOwner(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(`insert into opens values(?,?)`, hash(token), now()+600)
		return err
	})
}

// LocalJoinCode lets the runner in the same program connect the way any machine does.
func (h *Hub) LocalJoinCode(ctx context.Context) (code string, err error) {
	if err := h.needLocal(); err != nil {
		return "", err
	}
	return code, h.db.tx(ctx, func(tx *sql.Tx) error {
		userID, orgID, err := h.localOwner(ctx, tx)
		if err == nil {
			code, err = newCode(tx, orgID, userID)
		}
		return err
	})
}

func (h *Hub) openLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" { // a program peeking at the link must not use it up
		return
	}
	c := &call{h: h, w: w, r: r}
	q := r.URL.Query()
	key := rand.Text()
	var token string
	err := errNotFound
	if h.local() {
		err = fail(410, "used", "This link was already used, or is older than 10 minutes. Run `gatehouse up` again for a new one.")
		txErr := h.db.tx(r.Context(), func(tx *sql.Tx) error {
			res, err := tx.Exec(`delete from opens where hash=? and expires>?`, hash(q.Get("token")), now())
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return nil
			}
			userID, _, err := h.localOwner(r.Context(), tx)
			if err != nil {
				return err
			}
			token, err = newSession(r.Context(), tx, userID, key, c.oldToken())
			return err
		})
		if txErr != nil {
			h.reply(w, r, nil, txErr)
			return
		}
	}
	if token == "" {
		http.Error(w, err.Msg, err.Status)
		return
	}
	c.setCookie(cookieName, token, sessionLife)
	next := q.Get("next")
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\#\r\n\t") {
		next = "/"
	}
	http.Redirect(w, r, next+"#key="+key, http.StatusSeeOther)
}

// ---- Organisations and the people in them ----

func (c *call) orgView() map[string]any {
	return map[string]any{"id": c.mem.Org, "name": c.mem.Name, "other_approver": c.mem.OtherApprover, "passkey_approvals": c.mem.PasskeyApprovals}
}

func (c *call) orgGet() (any, error) {
	v := c.orgView()
	u, err := c.usage()
	v["usage"] = u
	return v, err
}

func (c *call) orgNew() (any, error) {
	var in struct{ Name string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	name := clean(in.Name, 80)
	if name == "" {
		return nil, fail(400, "no_name", "Please give the organisation a name.")
	}
	var id string
	err := c.h.db.tx(c.r.Context(), func(tx *sql.Tx) (err error) {
		var n int
		if err := tx.QueryRow(`select count(*) from members where user=? and role='owner'`, c.user.ID).Scan(&n); err != nil {
			return err
		}
		if n >= 20 {
			return fail(403, "too_many", "You already own 20 organisations, which is the most one person can have.")
		}
		id, err = createOrg(c.r.Context(), tx, name, c.user.ID)
		return err
	})
	return map[string]any{"id": id, "name": name, "role": "owner"}, err
}

func (c *call) orgPatch() (any, error) {
	var in struct {
		Name             *string
		OtherApprover    *bool `json:"other_approver"`
		PasskeyApprovals *bool `json:"passkey_approvals"`
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	var said []string
	onOff := map[bool]string{true: "on", false: "off"}
	if in.Name != nil {
		if n := clean(*in.Name, 80); n != "" && n != c.mem.Name {
			c.mem.Name = n
			said = append(said, "renamed the organisation to "+n)
		}
	}
	if in.OtherApprover != nil && *in.OtherApprover != c.mem.OtherApprover {
		if c.h.local() {
			return nil, fail(409, "alone", "You are the only person here, so nobody else could approve.")
		}
		c.mem.OtherApprover = *in.OtherApprover
		said = append(said, `turned "someone else must approve" `+onOff[*in.OtherApprover])
	}
	if in.PasskeyApprovals != nil && *in.PasskeyApprovals != c.mem.PasskeyApprovals {
		if *in.PasskeyApprovals && c.h.passkeys == nil {
			return nil, fail(409, "no_passkeys", "Passkeys do not work at this address, so approvals cannot require one.")
		}
		c.mem.PasskeyApprovals = *in.PasskeyApprovals
		said = append(said, `turned "approve with a passkey" `+onOff[*in.PasskeyApprovals])
	}
	if len(said) == 0 {
		return c.orgView(), nil
	}
	// Recorded first: a change that cannot be recorded does not happen.
	if err := c.note("settings", strings.Join(said, "; ")); err != nil {
		return nil, err
	}
	_, err := c.h.db.w.ExecContext(c.r.Context(), `update orgs set name=?, other_approver=?, passkey_approvals=? where id=?`,
		c.mem.Name, c.mem.OtherApprover, c.mem.PasskeyApprovals, c.mem.Org)
	c.org.kick(func(*sub) bool { return true }) // what each person may approve has changed
	return c.orgView(), err
}

func (c *call) actor() core.Actor { return core.Actor{Type: "user", ID: c.user.ID, Name: c.user.Name} }

func (c *call) note(kind, text string) error {
	return c.org.write(c.r.Context(), func(t *tx) error { return t.record(c.actor(), kind, nil, text, "") })
}

func (c *call) members() (any, error) {
	ctx := c.r.Context()
	people, invites := []map[string]any{}, []map[string]any{}
	err := rows(ctx, c.h.db.r, func(rs *sql.Rows) error {
		var id, name, email, role string
		var seen int64
		var elsewhere int
		err := rs.Scan(&id, &name, &email, &role, &seen, &elsewhere)
		m := map[string]any{"id": id, "name": name, "email": email, "role": role, "last_seen": nil, "can_reset": mayReset(c.mem.Role, role, elsewhere, id == c.user.ID)}
		if seen > 0 {
			m["last_seen"] = time.Unix(seen, 0).UTC()
		}
		people = append(people, m)
		return err
	}, `select u.id, u.name, u.email, m.role, coalesce((select max(seen) from sessions s where s.user=u.id),0), `+elsewhereCount+` from members m join users u on u.id=m.user where m.org=? order by m.joined`, c.mem.Org)
	if err != nil {
		return nil, err
	}
	if roles[c.mem.Role] >= admin {
		err = rows(ctx, c.h.db.r, func(rs *sql.Rows) error {
			var id, email, role string
			var exp int64
			err := rs.Scan(&id, &email, &role, &exp)
			invites = append(invites, map[string]any{"id": id, "email": email, "role": role, "expires_at": time.Unix(exp, 0).UTC()})
			return err
		}, `select id, email, role, expires from invites where org=? and expires>? order by expires desc`, c.mem.Org, now())
	}
	return map[string]any{"members": people, "invites": invites}, err
}

// target reads the member a change is about, inside the transaction that changes them.
func (c *call) target(tx *sql.Tx) (u user, role string, err error) {
	err = tx.QueryRow(`select u.id, u.name, u.email, m.role from members m join users u on u.id=m.user where m.org=? and m.user=?`, c.mem.Org, c.r.PathValue("id")).
		Scan(&u.ID, &u.Name, &u.Email, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return u, "", errNotFound
	}
	if err != nil {
		return u, "", err
	}
	// Read again here: the person asking may have lost their own role a moment ago.
	err = tx.QueryRow(`select role from members where org=? and user=?`, c.mem.Org, c.user.ID).Scan(&c.mem.Role)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotMember
	}
	return u, role, err
}

func lastOwner(tx *sql.Tx, org string) error {
	var n int
	if err := tx.QueryRow(`select count(*) from members where org=? and role='owner'`, org).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fail(409, "last_owner", "Every organisation needs an owner. Make someone else an owner first.")
	}
	return nil
}

func (c *call) memberRole() (any, error) {
	var in struct{ Role string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if roles[in.Role] == 0 {
		return nil, fail(400, "bad_role", "The role must be owner, admin, member or viewer.")
	}
	var who user
	err := c.h.db.tx(c.r.Context(), func(tx *sql.Tx) error {
		u, role, err := c.target(tx)
		if err != nil {
			return err
		}
		mine := roles[c.mem.Role]
		if mine < admin || ((role == "owner" || in.Role == "owner") && mine < owner) {
			return fail(403, "role", "Only an owner can do that.")
		}
		who = u
		if _, err := tx.Exec(`update members set role=? where org=? and user=?`, in.Role, c.mem.Org, u.ID); err != nil {
			return err
		}
		return lastOwner(tx, c.mem.Org)
	})
	if err != nil {
		return nil, err
	}
	c.org.kick(func(s *sub) bool { return s.user == who.ID })
	c.h.seatsChanged(c.mem.Org)
	return map[string]any{"ok": true}, c.note("role", fmt.Sprintf("made %s (%s) %s", who.Name, who.Email, in.Role))
}

func (c *call) memberRemove() (any, error) {
	keep := c.r.URL.Query().Get("keep_machines") == "1"
	var who user
	var machines []string
	err := c.h.db.tx(c.r.Context(), func(tx *sql.Tx) error {
		u, role, err := c.target(tx)
		if err != nil {
			return err
		}
		mine := roles[c.mem.Role]
		if u.ID != c.user.ID && (mine < admin || (role == "owner" && mine < owner)) {
			return fail(403, "role", "Only an owner or admin can remove people, and only an owner can remove an owner.")
		}
		who = u
		// What they handed out goes with them: invites, join codes and, unless kept, the machines they connected.
		for _, q := range []string{`delete from members where org=? and user=?`, `delete from invites where org=? and by=?`, `delete from codes where org=? and by=?`} {
			if _, err := tx.Exec(q, c.mem.Org, u.ID); err != nil {
				return err
			}
		}
		if !keep {
			rs, err := tx.Query(`delete from runners where org=? and by=? returning id`, c.mem.Org, u.ID)
			if err != nil {
				return err
			}
			defer rs.Close()
			for rs.Next() {
				var id string
				if err := rs.Scan(&id); err != nil {
					return err
				}
				machines = append(machines, id)
			}
			if err := rs.Err(); err != nil {
				return err
			}
		}
		return lastOwner(tx, c.mem.Org)
	})
	if err != nil {
		return nil, err
	}
	c.org.kick(func(s *sub) bool { return s.user == who.ID })
	names := []string{}
	for _, id := range machines {
		names = append(names, c.org.dropRunner(id))
	}
	c.h.seatsChanged(c.mem.Org)
	text := fmt.Sprintf("removed %s (%s)", who.Name, who.Email)
	if len(names) > 0 {
		text += ", and disconnected " + strings.Join(names, ", ")
	}
	return map[string]any{"ok": true, "machines": names}, c.note("removed", text)
}

// ---- Invites ----

func (c *call) inviteNew() (any, error) {
	var in struct{ Email, Role string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	email, err := goodEmail(in.Email)
	if err != nil {
		return nil, err
	}
	if in.Role == "" {
		in.Role = "member"
	}
	if roles[in.Role] == 0 {
		return nil, fail(400, "bad_role", "The role must be owner, admin, member or viewer.")
	}
	if in.Role == "owner" && c.mem.Role != "owner" {
		return nil, fail(403, "role", "Only an owner can invite another owner.")
	}
	st, err := c.billing(c.r.Context())
	if err != nil {
		return nil, err
	}
	if in.Role != "viewer" && !st.CanAddMember {
		return nil, fail(402, "plan", "%s", either(st.Notice, "Your plan does not allow more people. Viewers are always free."))
	}
	token := rand.Text() + rand.Text()
	expires := time.Now().Add(7 * 24 * time.Hour)
	err = c.h.db.tx(c.r.Context(), func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`select count(*) from members m join users u on u.id=m.user where m.org=? and u.email=?`, c.mem.Org, email).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fail(409, "already_member", "%s is already in %s.", email, c.mem.Name)
		}
		if err := tx.QueryRow(`select count(*) from invites where org=?`, c.mem.Org).Scan(&n); err != nil {
			return err
		}
		if err := c.h.roomForPerson(tx, c.mem.Org); err != nil {
			return err
		}
		if n >= 500 {
			return fail(409, "too_many", "There are 500 open invites already. Remove some first.")
		}
		_, err := tx.Exec(`insert into invites values(?,?,?,?,?,?,?)`, newID("i_"), hash(token), c.mem.Org, email, in.Role, c.user.ID, expires.Unix())
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"link": c.h.origin + "/invite?token=" + token, "expires_at": expires.UTC()}, c.note("invited", fmt.Sprintf("invited %s as %s", email, in.Role))
}

func either(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (c *call) inviteDelete() (any, error) {
	var email string
	err := c.h.db.w.QueryRowContext(c.r.Context(), `delete from invites where id=? and org=? returning email`, c.r.PathValue("id"), c.mem.Org).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, c.note("invited", "took back the invite for "+email)
}

func (h *Hub) roomForPerson(tx *sql.Tx, org string) error {
	var n int
	if err := tx.QueryRow(`select count(*) from members where org=?`, org).Scan(&n); err != nil {
		return err
	}
	if n >= h.c.Limits.People {
		return limitReached("This organisation already has %d people, which is the most it can have. Someone has to leave first.", n)
	}
	return nil
}

type invite struct{ org, orgName, email, role string }

var badInvite = fail(410, "bad_invite", "This invite was already used, taken back or is too old. Ask for a new one.")

// findInvite also checks that whoever sent it could still send it today.
func findInvite(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, token string) (i invite, err error) {
	var by string
	err = q.QueryRowContext(ctx, `select i.org, o.name, i.email, i.role, m.role from invites i join orgs o on o.id=i.org join members m on m.org=i.org and m.user=i.by
		where i.hash=? and i.expires>?`, hash(token), now()).Scan(&i.org, &i.orgName, &i.email, &i.role, &by)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (roles[by] < admin || (i.role == "owner" && by != "owner"))) {
		return i, badInvite
	}
	return i, err
}

func (c *call) inviteLook() (any, error) {
	if !c.h.limits.take("invite "+c.ip(), 60, 10*time.Minute) {
		return nil, tooMany
	}
	i, err := findInvite(c.r.Context(), c.h.db.r, c.r.PathValue("token"))
	if err != nil {
		return nil, err
	}
	var n int
	err = c.h.db.r.QueryRowContext(c.r.Context(), `select count(*) from users where email=?`, i.email).Scan(&n)
	return map[string]any{"org_name": i.orgName, "email": i.email, "role": i.role, "has_account": n > 0}, err
}

func (c *call) inviteAccept() (any, error) {
	var in struct{ Token, Name, Password string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if !c.h.limits.take("invite "+c.ip(), 60, 10*time.Minute) {
		return nil, tooMany
	}
	ctx := c.r.Context()
	i, err := findInvite(ctx, c.h.db.r, in.Token)
	if err != nil {
		return nil, err
	}
	if i.role != "viewer" {
		st, err := c.h.billingOf(ctx, i.org)
		if err != nil {
			return nil, err
		}
		if !st.CanAddMember {
			return nil, fail(402, "plan", "%s has no room for more people right now. Tell the person who invited you.", i.orgName)
		}
	}
	signedIn := c.signIn() == nil
	pass := ""
	if !signedIn {
		var n int
		if err := c.h.db.r.QueryRowContext(ctx, `select count(*) from users where email=?`, i.email).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, fail(401, "sign_in_first", "There is already an account for %s. Sign in with it, then open this invite again.", i.email)
		}
		if in.Name = clean(in.Name, 80); in.Name == "" {
			return nil, fail(400, "no_name", "Please give your name.")
		}
		if err := goodPassword(in.Password); err != nil {
			return nil, err
		}
		if pass, err = c.h.hashPassword(ctx, in.Password); err != nil {
			return nil, err
		}
	} else if c.user.Email != i.email {
		return nil, fail(403, "other_person", "This invite is for %s, but you are signed in as %s. Sign out first, or ask for an invite to your own address.", i.email, c.user.Email)
	}
	join := func(tx *sql.Tx) (string, error) {
		if i, err = findInvite(ctx, tx, in.Token); err != nil { // again, now that nobody else can use it
			return "", err
		}
		if _, err := tx.Exec(`delete from invites where hash=?`, hash(in.Token)); err != nil {
			return "", err
		}
		if err := c.h.roomForPerson(tx, i.org); err != nil {
			return "", err
		}
		if !signedIn {
			c.user = user{Name: in.Name, Email: i.email}
			if c.user.ID, err = addUser(tx, in.Name, i.email, pass); err != nil {
				return "", err
			}
		}
		r, err := tx.Exec(`insert into members values(?,?,?,?) on conflict do nothing`, i.org, c.user.ID, i.role, now())
		if err != nil {
			return "", err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return "", fail(409, "already_member", "You are already in %s.", i.orgName)
		}
		return c.user.ID, nil
	}
	if signedIn {
		err = c.h.db.tx(ctx, func(tx *sql.Tx) error { _, err := join(tx); return err })
	} else {
		_, err = c.begin(join)
	}
	if err != nil {
		return nil, err
	}
	c.h.seatsChanged(i.org)
	o, release, err := c.h.org(i.org)
	if err != nil {
		return nil, err
	}
	defer release()
	c.org = o
	return map[string]any{"ok": true, "org": i.org}, c.note("joined", fmt.Sprintf("joined as %s (%s)", i.role, i.email))
}

// ---- Billing ----

func (h *Hub) seatCount(ctx context.Context, org string) (n int, created time.Time, err error) {
	var at int64
	err = h.db.r.QueryRowContext(ctx, `select (select count(*) from members where org=o.id and role!='viewer'), o.created from orgs o where o.id=?`, org).Scan(&n, &at)
	return n, time.Unix(at, 0), err
}

func (h *Hub) billingOf(ctx context.Context, org string) (billing.Status, error) {
	a, err := billingStore{h.db}.BillingAccount(ctx, org)
	if err != nil {
		return billing.Status{}, err
	}
	n, created, err := h.seatCount(ctx, org)
	return h.c.Billing.Status(a, n, created), err
}

func (c *call) billing(ctx context.Context) (billing.Status, error) {
	return c.h.billingOf(ctx, c.mem.Org)
}

func (h *Hub) seatsChanged(org string) {
	if !h.c.Billing.Enabled() {
		return
	}
	h.bg.Go(func() {
		h.seats.Lock() // one at a time, each with the count as it is then
		defer h.seats.Unlock()
		ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
		defer cancel()
		n, _, err := h.seatCount(ctx, org)
		if err == nil {
			err = h.c.Billing.SetSeats(ctx, billingStore{h.db}, org, n)
		}
		if err != nil {
			h.c.Log.Error("telling the payment service about seats", "org", org, "err", err)
		}
	})
}

func (c *call) paid(link string, err error) (any, error) {
	if errors.Is(err, billing.ErrOff) {
		return nil, fail(404, "payments_off", "Payments are not turned on for this hub.")
	}
	if err != nil {
		c.h.c.Log.Error("payment page", "org", c.mem.Org, "err", err)
		return nil, fail(502, "payments", "The payment page could not be opened. Nothing was charged; please try again in a minute.")
	}
	return map[string]any{"url": link}, nil
}

func (c *call) checkout() (any, error) {
	n, _, err := c.h.seatCount(c.r.Context(), c.mem.Org)
	if err != nil {
		return nil, err
	}
	return c.paid(c.h.c.Billing.Checkout(c.r.Context(), billingStore{c.h.db}, c.mem.Org, c.user.Email, c.h.origin+"/plan", n))
}

func (c *call) portal() (any, error) {
	return c.paid(c.h.c.Billing.Portal(c.r.Context(), billingStore{c.h.db}, c.mem.Org, c.h.origin+"/plan"))
}
