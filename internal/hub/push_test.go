package hub

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// phone is a browser's end of Web Push: it can read what the hub sends (RFC 8291).
type phone struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func (p *phone) open(b []byte) string {
	salt, n := b[:16], int(b[20])
	from, text := b[21:21+n], b[21+n:]
	pub, _ := ecdh.P256().NewPublicKey(from)
	secret, _ := p.key.ECDH(pub)
	info := "WebPush: info\x00" + string(p.key.PublicKey().Bytes()) + string(from)
	ikm, _ := hkdf.Key(sha256.New, secret, p.auth, info, 32)
	key, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	c, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(c)
	out, err := g.Open(nil, nonce, text, nil)
	if err != nil {
		return err.Error()
	}
	return strings.TrimRight(string(out), "\x00\x02")
}

func TestPhoneIsKnocked(t *testing.T) {
	w := newWorld(t)
	got := make(chan string, 10)
	ph := &phone{auth: make([]byte, 16)}
	ph.key, _ = ecdh.P256().GenerateKey(rand.Reader)
	service := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
			t.Error("not signed by the hub")
		}
		if r.URL.Path == "/gone" {
			rw.WriteHeader(410)
			return
		}
		got <- ph.open(b)
		rw.WriteHeader(201)
	}))
	defer service.Close()
	sub := func(path string) map[string]any {
		return map[string]any{"endpoint": service.URL + path, "keys": map[string]any{"p256dh": b64(ph.key.PublicKey().Bytes()), "auth": b64(ph.auth)}}
	}
	ann, eve := w.signup("ann"), w.signup("eve")
	bob := ann.hire("bob", "member")
	bob.ok("POST", "/api/push/subscribe", sub("/bob"))
	bob.ok("POST", "/api/push/subscribe", sub("/gone"))
	eve.ok("POST", "/api/push/subscribe", sub("/eve"))
	bob.no(400, "bad_push", "POST", "/api/push/subscribe", map[string]any{"endpoint": "http://127.0.0.1/x"})
	a := ann.box()
	id := ann.start()
	knock := func() string {
		t.Helper()
		select {
		case s := <-got:
			return s
		case <-time.After(3 * time.Second):
			return ""
		}
	}

	// As shipped, the hub does not call its own network.
	a.ready(id, "h")
	time.Sleep(300 * time.Millisecond)
	if len(got) != 0 {
		t.Fatal("the hub called an address on its own machine")
	}
	if _, err := w.h.push.client.Get(service.URL); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("the hub can be made to call its own network: %v", err)
	}
	w.c.pushClient = service.Client()
	w.restart()
	a.ready(id, "h2")
	var n notice
	must(t, json.Unmarshal([]byte(knock()), &n))
	if n.Task != id || !strings.Contains(n.Title, "Ready") {
		t.Errorf("knock %+v", n)
	}
	time.Sleep(200 * time.Millisecond)
	var left int
	must(t, w.h.db.r.QueryRow(`select count(*) from push where endpoint like '%/gone'`).Scan(&left))
	if left != 0 || len(got) != 0 {
		t.Errorf("gone phones left: %d, extra knocks: %d", left, len(got))
	}
	ann.ok("DELETE", "/api/members/"+bob.me(), nil)
	a.send(a.event(id, core.AskOpened, core.Ask{ID: "q", Title: "Run?"}))
	time.Sleep(200 * time.Millisecond)
	if len(got) != 0 {
		t.Error("a removed person was knocked")
	}
	for s, want := range map[string]bool{"127.0.0.1": false, "10.1.2.3": false, "169.254.169.254": false, "::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "100.64.1.1": false, "64:ff9b::7f00:1": false, "8.8.8.8": true, "2606:4700::1": true} {
		if public(netip.MustParseAddr(s)) != want {
			t.Error(s)
		}
	}
}
