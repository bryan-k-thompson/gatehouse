package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

func newPasskeys(host, origin string) (*webauthn.WebAuthn, error) {
	return webauthn.New(&webauthn.Config{RPID: host, RPDisplayName: "Gatehouse", RPOrigins: []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired}})
}

func (h *Hub) routesPasskeys() {
	if h.passkeys == nil {
		return
	}
	h.handle("GET /api/passkeys", signed, (*call).keyList)
	h.handle("DELETE /api/passkeys/{id}", signed, (*call).keyDelete)
	h.handle("POST /api/passkeys/register/begin", signed, (*call).keyRegister)
	h.handle("POST /api/passkeys/register/finish", signed, (*call).keyRegistered)
	h.handle("POST /api/passkeys/approve/begin", member, (*call).keyApprove)
	if h.local() {
		return
	}
	h.handle("POST /api/passkeys/login/begin", open, (*call).keyLogin)
	h.handle("POST /api/passkeys/login/finish", open, (*call).keyLoggedIn)
}

// challenges are questions put to a passkey that were not answered yet. Each is for one purpose and works once.
type challenges struct {
	mu sync.Mutex
	m  map[string]challenge
}

type challenge struct {
	purpose string // what the answer may be used for, down to the task, commit and reason
	data    webauthn.SessionData
	ends    time.Time
}

const challengeCookie = "gh_passkey"

func (c *call) challenge(purpose string, d *webauthn.SessionData) error {
	id := rand.Text()
	p := &c.h.pending
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]challenge{}
	}
	if len(p.m) > 20_000 {
		return tooMany
	}
	p.m[id] = challenge{purpose, *d, time.Now().Add(5 * time.Minute)}
	c.setCookie(challengeCookie, id, 5*time.Minute)
	return nil
}

var keyFailed = fail(400, "passkey_failed", "The passkey did not work. Please try again.")

func (c *call) challenged(purpose string) (webauthn.SessionData, error) {
	k, err := c.r.Cookie(challengeCookie)
	if err != nil {
		return webauthn.SessionData{}, keyFailed
	}
	p := &c.h.pending
	p.mu.Lock()
	defer p.mu.Unlock()
	ch, ok := p.m[k.Value]
	delete(p.m, k.Value)
	if !ok || ch.purpose != purpose || time.Now().After(ch.ends) {
		return webauthn.SessionData{}, keyFailed
	}
	return ch.data, nil
}

func (p *challenges) sweep() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, ch := range p.m {
		if time.Now().After(ch.ends) {
			delete(p.m, k)
		}
	}
}

// keyUser is a person as the passkey library sees them.
type keyUser struct {
	user
	creds []webauthn.Credential
}

func (u *keyUser) WebAuthnID() []byte                         { return []byte(u.ID) }
func (u *keyUser) WebAuthnName() string                       { return u.Email }
func (u *keyUser) WebAuthnDisplayName() string                { return u.Name }
func (u *keyUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (d *db) keyUser(ctx context.Context, id string) (*keyUser, error) {
	u := &keyUser{}
	if err := d.r.QueryRowContext(ctx, `select id, name, email from users where id=?`, id).Scan(&u.ID, &u.Name, &u.Email); err != nil {
		return nil, err
	}
	return u, rows(ctx, d.r, func(rs *sql.Rows) error {
		var s string
		var k webauthn.Credential
		if err := rs.Scan(&s); err != nil {
			return err
		}
		err := json.Unmarshal([]byte(s), &k)
		u.creds = append(u.creds, k)
		return err
	}, `select cred from passkeys where user=?`, id)
}

// recent asks for a fresh sign-in before changing what can approve: a borrowed open laptop is not enough.
func (c *call) recent() error {
	if time.Since(c.sess.Created) > 10*time.Minute {
		return fail(403, "sign_in_again", "To change passkeys, please sign out and sign in again first.")
	}
	return nil
}

func (c *call) keyList() (any, error) {
	list := []map[string]any{}
	err := rows(c.r.Context(), c.h.db.r, func(rs *sql.Rows) error {
		var id, name string
		var created, used int64
		err := rs.Scan(&id, &name, &created, &used)
		k := map[string]any{"id": id, "name": name, "created_at": time.Unix(created, 0).UTC(), "last_used": nil}
		if used > 0 {
			k["last_used"] = time.Unix(used, 0).UTC()
		}
		list = append(list, k)
		return err
	}, `select id, name, created, used from passkeys where user=? order by created`, c.user.ID)
	return map[string]any{"passkeys": list}, err
}

func (c *call) keyDelete() (any, error) {
	if err := c.recent(); err != nil {
		return nil, err
	}
	r, err := c.h.db.w.ExecContext(c.r.Context(), `delete from passkeys where id=? and user=?`, c.r.PathValue("id"), c.user.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	return map[string]any{"ok": true}, nil
}

func (c *call) keyRegister() (any, error) {
	if err := c.recent(); err != nil {
		return nil, err
	}
	u, err := c.h.db.keyUser(c.r.Context(), c.user.ID)
	if err != nil {
		return nil, err
	}
	if len(u.creds) >= 20 {
		return nil, fail(409, "too_many", "You have 20 passkeys already. Remove one first.")
	}
	opts, d, err := c.h.passkeys.BeginRegistration(u, webauthn.WithExclusions(webauthn.Credentials(u.creds).CredentialDescriptors()))
	if err != nil {
		return nil, err
	}
	return opts, c.challenge("register "+c.sess.Hash, d)
}

func (c *call) keyRegistered() (any, error) {
	var in struct {
		Name       string
		Credential json.RawMessage
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if err := c.recent(); err != nil {
		return nil, err
	}
	d, err := c.challenged("register " + c.sess.Hash)
	if err != nil {
		return nil, err
	}
	u, err := c.h.db.keyUser(c.r.Context(), c.user.ID)
	if err != nil {
		return nil, err
	}
	p, err := protocol.ParseCredentialCreationResponseBody(bytes.NewReader(in.Credential))
	if err != nil {
		return nil, keyFailed
	}
	k, err := c.h.passkeys.CreateCredential(u, d, p)
	if err != nil {
		return nil, keyFailed
	}
	b, err := json.Marshal(k)
	if err != nil {
		return nil, err
	}
	name := either(clean(in.Name, 60), "Passkey")
	id := base64.RawURLEncoding.EncodeToString(k.ID)
	r, err := c.h.db.w.ExecContext(c.r.Context(), `insert into passkeys values(?,?,?,?,?,0) on conflict do nothing`, id, c.user.ID, name, string(b), now())
	if err != nil {
		return nil, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil, keyFailed
	}
	return map[string]any{"ok": true, "id": id, "name": name}, nil
}

func (c *call) keyLogin() (any, error) {
	if !c.h.limits.take("passkey "+c.ip(), 100, 10*time.Minute) {
		return nil, tooMany
	}
	opts, d, err := c.h.passkeys.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, err
	}
	return opts, c.challenge("login", d)
}

func (c *call) keyLoggedIn() (any, error) {
	var in struct{ Credential json.RawMessage }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	d, err := c.challenged("login")
	if err != nil {
		return nil, err
	}
	p, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(in.Credential))
	if err != nil {
		return nil, keyFailed
	}
	var who *keyUser
	k, err := c.h.passkeys.ValidateDiscoverableLogin(func(_, handle []byte) (webauthn.User, error) {
		who, err = c.h.db.keyUser(c.r.Context(), string(handle))
		return who, err
	}, d, p)
	if err != nil || who == nil {
		return nil, keyFailed
	}
	if err := c.keyUsed(k); err != nil {
		return nil, err
	}
	return c.begin(func(*sql.Tx) (string, error) { return who.ID, nil })
}

// keyUsed notes the key's own counter. One that goes backwards means the key was copied.
func (c *call) keyUsed(k *webauthn.Credential) error {
	if k.Authenticator.CloneWarning {
		return fail(403, "passkey_copied", "This passkey looks like a copy, so it was refused. Remove it and add a new one.")
	}
	b, err := json.Marshal(k)
	if err != nil {
		return err
	}
	r, err := c.h.db.w.ExecContext(c.r.Context(), `update passkeys set cred=?, used=? where id=?`, string(b), now(), base64.RawURLEncoding.EncodeToString(k.ID))
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 { // removed a moment ago
		return keyFailed
	}
	return nil
}

func (c *call) approvalPurpose(task, head, override string) string {
	b, _ := json.Marshal([]string{"approve", c.sess.Hash, c.mem.Org, task, head, override})
	return string(b)
}

func (c *call) keyApprove() (any, error) {
	var in struct{ Task, Head, Override string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if c.org.task(in.Task) == nil {
		return nil, errNotFound
	}
	u, err := c.h.db.keyUser(c.r.Context(), c.user.ID)
	if err != nil {
		return nil, err
	}
	if len(u.creds) == 0 {
		return nil, fail(409, "no_passkey", "You have no passkey yet. Add one in your settings first.")
	}
	opts, d, err := c.h.passkeys.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, err
	}
	return opts, c.challenge(c.approvalPurpose(in.Task, in.Head, in.Override), d)
}

// checkKey makes sure this person's passkey was used for exactly this purpose.
func (c *call) checkKey(purpose string, answer json.RawMessage) error {
	d, err := c.challenged(purpose)
	if err != nil {
		return err
	}
	u, err := c.h.db.keyUser(c.r.Context(), c.user.ID)
	if err != nil {
		return err
	}
	p, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(answer))
	if err != nil {
		return keyFailed
	}
	k, err := c.h.passkeys.ValidateLogin(u, d, p)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return keyFailed
	}
	return c.keyUsed(k)
}
