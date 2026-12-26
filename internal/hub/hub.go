// Package hub is the shared half of Gatehouse: the page, sign-in, organisations, the live board and the record of who
// approved what. It never runs anyone's code.
//
// Every request goes through one door (handle), which works out who is asking and hands over exactly one organisation.
// Nothing past that door can name another one.
package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/billing"
	"gatehouse/internal/disk"

	"github.com/go-webauthn/webauthn/webauthn"
	"golang.org/x/sync/semaphore"
)

type Config struct {
	Dir        string // where the hub keeps its files
	Mode       string // "local": one person on this machine. "team": accounts and organisations
	URL        string // exactly what the browser's address bar shows, e.g. http://127.0.0.1:4717
	OpenSignup bool   // false: only the first person can sign up, then only invited people
	TrustProxy bool   // take the caller's address from X-Forwarded-For; only right behind your own proxy
	Web        fs.FS
	Billing    *billing.Service
	Limits     Limits // for each organisation; zero fields mean the usual
	Version    string
	Log        *slog.Logger

	pushClient *http.Client // for tests
}

type Hub struct {
	c        Config
	origin   string
	host     string
	secure   bool
	db       *db
	mux      *http.ServeMux
	pages    map[string]page
	limits   limiter
	hashing  chan struct{} // password hashing is heavy on purpose, so only a few at once
	passkeys *webauthn.WebAuthn
	pending  challenges
	push     *pusher
	seats    sync.Mutex
	reading  *semaphore.Weighted
	showing  *semaphore.Weighted

	mu   sync.Mutex
	orgs map[string]*org
	stop context.CancelFunc
	ctx  context.Context
	bg   sync.WaitGroup
}

func Open(c Config) (*Hub, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("the hub's address %q is not a web address like https://gatehouse.example.com", c.URL)
	}
	if c.Mode != "local" && c.Mode != "team" {
		return nil, fmt.Errorf("unknown hub mode %q", c.Mode)
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if err := disk.MakeDir(filepath.Join(c.Dir, "orgs")); err != nil {
		return nil, fmt.Errorf("could not make the hub's folder: %w", err)
	}
	clearHalfDone(c.Dir)
	u.Host = strings.ToLower(u.Host)
	if (u.Scheme == "http" && u.Port() == "80") || (u.Scheme == "https" && u.Port() == "443") {
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port()) // browsers leave the usual port out
	}
	h := &Hub{c: c, origin: u.Scheme + "://" + u.Host, host: u.Host, secure: u.Scheme == "https",
		orgs: map[string]*org{}, hashing: make(chan struct{}, 2), reading: semaphore.NewWeighted(hubReading), showing: semaphore.NewWeighted(hubShowing)}
	h.c.Limits = c.Limits.filled(c.Mode == "local")
	h.ctx, h.stop = context.WithCancel(context.Background())
	if h.db, err = openControl(filepath.Join(c.Dir, "control.db")); err != nil {
		return nil, fmt.Errorf("could not open the hub's files: %w", err)
	}
	if net.ParseIP(u.Hostname()) == nil { // browsers do not allow passkeys on a bare IP address
		h.passkeys, err = newPasskeys(u.Hostname(), h.origin)
		if err != nil {
			h.db.close()
			return nil, err
		}
	}
	if h.pages, err = loadPages(c.Web); err != nil {
		h.db.close()
		return nil, err
	}
	if h.push, err = newPusher(h); err != nil {
		h.db.close()
		return nil, err
	}
	h.routes()
	h.bg.Go(h.housekeeping)
	return h, nil
}

// Close ends every open stream and closes the files. Being killed instead is also safe.
func (h *Hub) Close() error {
	h.stop()
	h.mu.Lock()
	orgs := h.orgs
	h.orgs = nil
	h.mu.Unlock()
	for _, o := range orgs {
		o.close()
	}
	h.bg.Wait()
	return h.db.close()
}

// Handler is the whole hub.
func (h *Hub) Handler() http.Handler { return http.HandlerFunc(h.serve) }

// Server has time limits that suit long-lived streams.
func (h *Hub) Server() *http.Server {
	return &http.Server{Handler: h.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return h.ctx }}
}

func (h *Hub) local() bool { return h.c.Mode == "local" }

// ---- One door ----

// Fail is an error people see as is.
type Fail struct {
	Status int
	Code   string
	Msg    string
	Extra  map[string]any
}

func (f *Fail) Error() string { return f.Msg }

func fail(status int, code, msg string, args ...any) *Fail {
	if len(args) > 0 {
		msg = fmt.Sprintf(msg, args...)
	}
	return &Fail{Status: status, Code: code, Msg: msg}
}

var errNotFound = fail(404, "not_found", "That is not here. It may have been removed, or the link is wrong.")

// call is one request after the door: who is asking and the one organisation they asked for.
type call struct {
	h    *Hub
	w    http.ResponseWriter
	r    *http.Request
	body []byte
	sess session
	user user
	org  *org
	mem  membership

	waits bool // mostly waits, for news or for a machine, instead of working
}

type level int

const (
	open   level = iota // no sign-in needed
	signed              // signed in, any organisation
	viewer              // and inside one organisation, at least this role
	member
	admin
	owner
)

var roles = map[string]level{"viewer": viewer, "member": member, "admin": admin, "owner": owner}

func (h *Hub) handle(pattern string, need level, fn func(*call) (any, error)) {
	h.route(pattern, need, false, fn)
}

func (h *Hub) handleWaiting(pattern string, need level, fn func(*call) (any, error)) {
	h.route(pattern, need, true, fn)
}

func (h *Hub) route(pattern string, need level, waits bool, fn func(*call) (any, error)) {
	h.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c := &call{h: h, w: w, r: r, waits: waits}
		out, err := c.enter(need, fn)
		h.reply(w, r, out, err)
	})
}

func (c *call) enter(need level, fn func(*call) (any, error)) (any, error) {
	h, r := c.h, c.r
	if err := h.sameOrigin(r); err != nil {
		return nil, err
	}
	if r.Method != "GET" {
		// The body is read before the rights are checked, so a slow sender cannot outlive losing them.
		_ = http.NewResponseController(c.w).SetReadDeadline(time.Now().Add(30 * time.Second))
		var err error
		if c.body, err = io.ReadAll(http.MaxBytesReader(c.w, r.Body, 1<<20)); err != nil {
			return nil, fail(413, "too_large", "That is too long to send in one go.")
		}
		_ = http.NewResponseController(c.w).SetReadDeadline(time.Time{})
	}
	if need == open {
		return fn(c)
	}
	if err := c.signIn(); err != nil {
		return nil, err
	}
	if need == signed {
		return fn(c)
	}
	id := r.Header.Get("X-Org")
	if id == "" {
		id = r.URL.Query().Get("org")
	}
	var err error
	if c.mem, err = h.db.membership(r.Context(), c.user.ID, id); err != nil {
		return nil, err
	}
	if roles[c.mem.Role] < need {
		return nil, fail(403, "role", "Your role here is %s, which does not allow this. Ask an owner or admin of %s.", c.mem.Role, c.mem.Name)
	}
	var release func()
	if c.org, release, err = h.org(c.mem.Org); err != nil {
		return nil, err
	}
	defer release()
	if !c.waits {
		// Work for one organisation takes at most half the processors, so there is always room for the others.
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if c.org.working.Acquire(ctx, 1) != nil {
			return nil, fail(503, "busy", "Your organisation is asking for a lot at once. Please try again in a moment.")
		}
		defer c.org.working.Release(1)
	}
	return fn(c)
}

// signIn finds who is asking from the cookie alone (and, on one machine, the page key).
func (c *call) signIn() error {
	out := fail(401, "signed_out", "Please sign in.")
	if c.h.local() {
		out = fail(401, "open_link", "Open Gatehouse again from the terminal: run `gatehouse up` and use the link it prints.")
	}
	out.Extra = c.h.front(c.r.Context())
	var token string
	for _, k := range c.r.Cookies() {
		if k.Name == cookieName {
			if token != "" {
				return out // two cookies means someone else planted one
			}
			token = k.Value
		}
	}
	if token == "" {
		return out
	}
	var ok bool
	var err error
	if c.sess, c.user, ok, err = c.h.db.session(c.r.Context(), token); err != nil {
		return err
	}
	if !ok || (c.h.local() && !sameHash(c.r.Header.Get("X-Gatehouse"), c.sess.Key)) {
		return out
	}
	return nil
}

func (h *Hub) sameOrigin(r *http.Request) error {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return fail(403, "origin", "This request came from another website, so it was refused.")
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		return nil
	}
	key := r.Header.Get("X-Gatehouse") // on one machine this is the page key, which signIn checks
	if (h.local() && key == "") || (!h.local() && key != "1") || !strings.EqualFold(r.Header.Get("Origin"), h.origin) {
		return fail(403, "origin", "This request did not come from the Gatehouse page, so it was refused. Open %s and try again.", h.origin)
	}
	return nil
}

func (c *call) read(into any) error {
	if len(c.body) == 0 {
		return nil
	}
	if err := json.Unmarshal(c.body, into); err != nil {
		return fail(400, "bad_request", "The request could not be read. Reload the page and try again.")
	}
	return nil
}

// raw is an answer written out piece by piece.
type raw struct {
	kind    string
	name    string
	body    func(io.Writer) error
	release func() // of the memory held for it
}

type done struct{} // the handler already answered

func (h *Hub) reply(w http.ResponseWriter, r *http.Request, out any, err error) {
	if err != nil {
		var f *Fail
		if !errors.As(err, &f) {
			if r.Context().Err() == nil {
				h.c.Log.Error("request failed", "call", r.Pattern, "err", err)
			}
			f = fail(500, "internal", "Something went wrong on the hub. Nothing was lost; please try again.")
		}
		body := map[string]any{"error": f.Msg, "code": f.Code}
		for k, v := range f.Extra {
			body[k] = v
		}
		writeJSON(w, f.Status, body)
		return
	}
	switch v := out.(type) {
	case done:
	case raw:
		w.Header().Set("Content-Type", v.kind)
		if v.name != "" {
			w.Header().Set("Content-Disposition", `attachment; filename="`+v.name+`"`)
		}
		if v.release != nil {
			defer v.release()
		}
		out := http.NewResponseController(w)
		_ = out.SetWriteDeadline(time.Now().Add(answerTime))
		if v.body(w) != nil {
			panic(http.ErrAbortHandler) // half an answer must not look like a whole one
		}
		if out.Flush() == nil {
			_ = out.SetWriteDeadline(time.Time{})
		}
	default:
		writeJSON(w, 200, out)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
	"manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func (h *Hub) serve(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", csp)
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cross-Origin-Opener-Policy", "same-origin")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	hd.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	hd.Set("Cache-Control", "no-store")
	if h.secure {
		hd.Set("Strict-Transport-Security", "max-age=31536000")
	}
	if r.URL.Path == "/healthz" {
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	// A hostile page can point its own name at this machine; its requests then carry that name here.
	if !strings.EqualFold(r.Host, h.host) {
		h.reply(w, r, nil, fail(421, "wrong_address", "Gatehouse only answers at %s.", h.origin))
		return
	}
	h.mux.ServeHTTP(w, r)
}

func (h *Hub) routes() {
	h.mux = http.NewServeMux()
	h.routesPeople()
	h.routesPasskeys()
	h.routesTasks()
	h.routesRunner()
	h.routesRecord()
	h.routesPush()
	h.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { h.reply(w, r, nil, errNotFound) })
	h.mux.HandleFunc("/runner/", func(w http.ResponseWriter, r *http.Request) { h.reply(w, r, nil, errNotFound) })
	h.mux.HandleFunc("/", h.servePage)
}

// ---- The page ----

type page struct {
	body []byte
	kind string
	tag  string
}

func loadPages(f fs.FS) (map[string]page, error) {
	out := map[string]page{}
	if f == nil {
		return out, nil
	}
	kinds := map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8",
		".svg": "image/svg+xml", ".png": "image/png", ".ico": "image/x-icon", ".woff2": "font/woff2", ".json": "application/json",
		".webmanifest": "application/manifest+json"}
	err := fs.WalkDir(f, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(f, p)
		sum := sha256.Sum256(b)
		kind := kinds[filepath.Ext(p)]
		if kind == "" {
			kind = "text/plain; charset=utf-8"
		}
		out["/"+p] = page{b, kind, `"` + hex.EncodeToString(sum[:12]) + `"`}
		return err
	})
	out["/"] = out["/index.html"]
	return out, err
}

func (h *Hub) servePage(w http.ResponseWriter, r *http.Request) {
	p, ok := h.pages[r.URL.Path]
	if !ok || p.body == nil {
		http.Error(w, "There is no page here. Start at "+h.origin, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", p.kind)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", p.tag)
	if r.Header.Get("If-None-Match") == p.tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(p.body)
}

// ---- Organisations: one open file each, shared by the requests using it ----

func (h *Hub) org(id string) (*org, func(), error) {
	h.mu.Lock()
	if h.orgs == nil {
		h.mu.Unlock()
		return nil, nil, fail(503, "closing", "The hub is restarting. Please try again in a moment.")
	}
	o := h.orgs[id]
	if o == nil {
		o = &org{id: id, h: h}
		h.orgs[id] = o
	}
	o.refs++
	h.mu.Unlock()
	release := func() {
		h.mu.Lock()
		o.refs--
		o.used = time.Now()
		h.mu.Unlock()
	}
	o.once.Do(func() { o.err = o.open() })
	if o.err != nil {
		h.mu.Lock()
		if h.orgs[id] == o {
			delete(h.orgs, id) // so the next request tries again
		}
		h.mu.Unlock()
		release()
		return nil, nil, o.err
	}
	return o, release, nil
}

func (h *Hub) housekeeping() {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for n := 1; ; n++ {
		select {
		case <-h.ctx.Done():
			return
		case <-tick.C:
		}
		var idle, live []*org
		h.mu.Lock()
		for id, o := range h.orgs {
			if o.refs == 0 && !o.used.IsZero() && time.Since(o.used) > 10*time.Minute {
				delete(h.orgs, id)
				idle = append(idle, o)
			} else if o.ready.Load() {
				live = append(live, o)
			}
		}
		h.mu.Unlock()
		for _, o := range idle {
			o.close()
		}
		for _, o := range live {
			o.noticeOffline()
			if n%5 == 0 {
				if err := o.listen(time.Now()); err != nil && h.ctx.Err() == nil {
					h.c.Log.Error("looking for silent tasks", "org", o.id, "err", err)
				}
			}
		}
		if n%100 == 0 {
			h.limits.sweep()
			h.pending.sweep()
			if err := h.db.sweep(h.ctx); err != nil && h.ctx.Err() == nil {
				h.c.Log.Error("clearing old sign-ins", "err", err)
			}
		}
	}
}

// ---- Small helpers ----

func newID(prefix string) string { return prefix + strings.ToLower(rand.Text()[:16]) }

func hash(secret string) string {
	s := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(s[:])
}

// clean makes a name or title safe to show on one line.
func clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return cut(strings.Join(strings.Fields(s), " "), limit)
}

func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && s[limit]&0xc0 == 0x80 {
		limit--
	}
	return s[:limit]
}
