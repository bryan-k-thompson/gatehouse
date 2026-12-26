package hub

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"gatehouse/internal/billing"
	"gatehouse/internal/disk"

	_ "modernc.org/sqlite"
)

// db is one SQLite file: a single writer, several readers.
type db struct{ w, r *sql.DB }

// dsn asks for every commit to be on the disk itself before it counts, also where a plain sync stops short of that: on a
// Mac (fullfsync) and on disks where SQLite cannot use its log file (EXTRA).
func dsn(path string) string {
	return "file:" + url.PathEscape(path) + "?_pragma=busy_timeout(10000)&_pragma=fullfsync(1)&_pragma=checkpoint_fullfsync(1)&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(EXTRA)&_pragma=foreign_keys(1)&_txlock=immediate"
}

// openDB opens a file and brings it up to date. steps are the changes to its layout, oldest first; a step that was ever
// released is never edited, only followed by another.
func openDB(path string, steps []string) (*db, error) {
	// Made here first so the file is private from its first byte.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	if err := disk.SyncDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	w, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	if err := upgrade(w, steps); err != nil {
		w.Close()
		return nil, err
	}
	r, err := sql.Open("sqlite", dsn(path)+"&_pragma=query_only(1)&_pragma=cache_size(-500)")
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(4)
	r.SetMaxIdleConns(4)
	return &db{w, r}, nil
}

func upgrade(w *sql.DB, steps []string) error {
	var at int
	if err := w.QueryRow(`pragma user_version`).Scan(&at); err != nil {
		return err
	}
	if at > len(steps) {
		return errors.New("these files were made by a newer Gatehouse. Install that version again, or restore a backup from before the update")
	}
	for ; at < len(steps); at++ {
		// A step and its number go in together, so being killed half-way leaves the file as it was.
		tx, err := w.Begin()
		if err != nil {
			return err
		}
		if _, err = tx.Exec(steps[at]); err == nil {
			_, err = tx.Exec(fmt.Sprintf(`pragma user_version=%d`, at+1))
		}
		if err != nil {
			tx.Rollback()
			return fmt.Errorf("bringing the files up to date, step %d: %w", at+1, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (d *db) close() error {
	d.r.Close()
	return d.w.Close()
}

func (d *db) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Secrets (session, invite, join and machine tokens) are kept only as hashes.
var controlSteps = []string{`
create table if not exists meta(k text primary key, v text not null);
create table if not exists users(id text primary key, name text not null, email text not null unique, pass text not null, created int not null);
create table if not exists sessions(hash text primary key, user text not null references users(id) on delete cascade, key text not null, created int not null, seen int not null);
create table if not exists orgs(id text primary key, name text not null, created int not null, other_approver int not null default 0,
  passkey_approvals int not null default 0, sign_key text not null, billing text not null default '{}', rec_seq int not null default 0, rec_hash text not null default '');
create table if not exists members(org text not null references orgs(id), user text not null references users(id), role text not null, joined int not null, primary key(user, org));
create index if not exists members_org on members(org);
create table if not exists invites(id text primary key, hash text not null unique, org text not null, email text not null, role text not null, by text not null, expires int not null);
create table if not exists codes(hash text primary key, org text not null, by text not null, expires int not null);
create table if not exists runners(id text primary key, org text not null, hash text not null unique, by text not null, name text not null, joined int not null);
create index if not exists runners_org on runners(org);
create table if not exists passkeys(id text primary key, user text not null references users(id) on delete cascade, name text not null, cred text not null, created int not null, used int not null);
create table if not exists push(endpoint text primary key, user text not null references users(id) on delete cascade, sub text not null);
create table if not exists opens(hash text primary key, expires int not null);
`, `
create table machines(org text not null, secret text not null, runner text not null, primary key(org, secret));
create table resets(user text primary key references users(id) on delete cascade, hash text not null unique, org text not null, by text not null, expires int not null);
`}

func openControl(path string) (*db, error) { return openDB(path, controlSteps) }

const (
	sessionLife = 30 * 24 * time.Hour
	cookieName  = "gh_session"
)

type user struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type session struct {
	Hash, Key string
	Created   time.Time
}

type membership struct {
	Org, Name, Role  string
	OtherApprover    bool
	PasskeyApprovals bool
	Created          time.Time
}

func now() int64 { return time.Now().Unix() }

func (d *db) session(ctx context.Context, token string) (s session, u user, ok bool, err error) {
	var created, seen int64
	h := hash(token)
	err = d.r.QueryRowContext(ctx, `select s.key, s.created, s.seen, u.id, u.name, u.email from sessions s join users u on u.id=s.user where s.hash=? and s.seen>?`,
		h, time.Now().Add(-sessionLife).Unix()).Scan(&s.Key, &created, &seen, &u.ID, &u.Name, &u.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return s, u, false, nil
	}
	if err != nil {
		return s, u, false, err
	}
	s.Hash, s.Created = h, time.Unix(created, 0)
	if now()-seen > 3600 {
		_, err = d.w.ExecContext(ctx, `update sessions set seen=? where hash=?`, now(), h)
	}
	return s, u, true, err
}

// newSession always makes a fresh token: one that was in the browser before sign-in is never taken over.
func newSession(ctx context.Context, tx *sql.Tx, userID, pageKey, old string) (token string, err error) {
	if old != "" {
		if _, err = tx.ExecContext(ctx, `delete from sessions where hash=?`, hash(old)); err != nil {
			return "", err
		}
	}
	token = rand.Text() + rand.Text()
	key := ""
	if pageKey != "" {
		key = hash(pageKey)
	}
	_, err = tx.ExecContext(ctx, `insert into sessions values(?,?,?,?,?)`, hash(token), userID, key, now(), now())
	return token, err
}

func sameHash(secret, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(hash(secret)), []byte(want)) == 1
}

var errNotMember = fail(403, "not_member", "You are not a member of that organisation.")

// membership is the only way to an organisation: it answers the same for one that does not exist and one that is not yours.
func (d *db) membership(ctx context.Context, userID, org string) (m membership, err error) {
	var created int64
	err = d.r.QueryRowContext(ctx, `select o.id, o.name, m.role, o.other_approver, o.passkey_approvals, o.created from members m join orgs o on o.id=m.org
		where m.user=? and (?='' or m.org=?) order by m.joined, m.org limit 1`, userID, org, org).
		Scan(&m.Org, &m.Name, &m.Role, &m.OtherApprover, &m.PasskeyApprovals, &created)
	m.Created = time.Unix(created, 0)
	if errors.Is(err, sql.ErrNoRows) {
		if org == "" {
			return m, fail(403, "no_org", "You are not in any organisation. Ask for an invite, or make a new one.")
		}
		return m, errNotMember
	}
	return m, err
}

func createOrg(ctx context.Context, tx *sql.Tx, name, owner string) (string, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	id := newID("o_")
	if _, err = tx.ExecContext(ctx, `insert into orgs(id,name,created,sign_key) values(?,?,?,?)`, id, name, now(), string(encodeSeed(key))); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `insert into members values(?,?,?,?)`, id, owner, "owner", now())
	return id, err
}

func (d *db) sweep(ctx context.Context) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{`delete from invites where expires<?`, `delete from codes where expires<?`, `delete from opens where expires<?`, `delete from resets where expires<?`} {
			if _, err := tx.ExecContext(ctx, q, now()); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `delete from sessions where seen<?`, time.Now().Add(-sessionLife).Unix())
		return err
	})
}

func (d *db) meta(k string, make func() (string, error)) (v string, err error) {
	err = d.tx(context.Background(), func(tx *sql.Tx) error {
		err := tx.QueryRow(`select v from meta where k=?`, k).Scan(&v)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if v, err = make(); err != nil {
			return err
		}
		_, err = tx.Exec(`insert into meta values(?,?)`, k, v)
		return err
	})
	return v, err
}

// rows runs a query and calls scan for each row.
func rows(ctx context.Context, d *sql.DB, scan func(*sql.Rows) error, q string, args ...any) error {
	rs, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rs.Close()
	for rs.Next() {
		if err := scan(rs); err != nil {
			return err
		}
	}
	return rs.Err()
}

// ---- What billing keeps with us ----

type billingStore struct{ d *db }

func (b billingStore) BillingAccount(ctx context.Context, org string) (a billing.Account, err error) {
	var s string
	err = b.d.r.QueryRowContext(ctx, `select billing from orgs where id=?`, org).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return a, billing.ErrNoOrg
	}
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal([]byte(s), &a)
}

func (b billingStore) UpdateBillingAccount(ctx context.Context, org string, fn func(*billing.Account) error) error {
	return b.d.tx(ctx, func(tx *sql.Tx) error {
		var s string
		var a billing.Account
		err := tx.QueryRowContext(ctx, `select billing from orgs where id=?`, org).Scan(&s)
		if errors.Is(err, sql.ErrNoRows) {
			return billing.ErrNoOrg
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(s), &a); err != nil {
			return err
		}
		if err := fn(&a); err != nil {
			return err
		}
		out, err := json.Marshal(a)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `update orgs set billing=? where id=?`, string(out), org)
		return err
	})
}
