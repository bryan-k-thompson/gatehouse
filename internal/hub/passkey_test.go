package hub

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

// authenticator is a passkey in software: one P-256 key, no attestation.
type authenticator struct {
	key    *ecdsa.PrivateKey
	id     []byte
	user   string
	origin string
	count  uint32
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func cborHead(major byte, n int) []byte {
	if n < 24 {
		return []byte{major<<5 | byte(n)}
	}
	return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
}

func (a *authenticator) data(flags byte) []byte {
	a.count++
	rp := sha256.Sum256([]byte("localhost"))
	return binary.BigEndian.AppendUint32(append(rp[:], flags), a.count)
}

func (a *authenticator) client(kind, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": a.origin, "crossOrigin": false})
	return b
}

func (a *authenticator) create(challenge string) map[string]any {
	pub, _ := a.key.PublicKey.Bytes()
	d := append(a.data(0x45), make([]byte, 16)...)
	d = binary.BigEndian.AppendUint16(d, uint16(len(a.id)))
	d = append(d, a.id...)
	d = append(d, 0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 32)
	d = append(append(append(d, pub[1:33]...), 0x22, 0x58, 32), pub[33:]...)
	o := append([]byte{0xa3}, append(cborHead(3, 3), "fmt"...)...)
	o = append(append(o, cborHead(3, 4)...), "none"...)
	o = append(append(append(o, cborHead(3, 7)...), "attStmt"...), 0xa0)
	o = append(append(append(append(o, cborHead(3, 8)...), "authData"...), cborHead(2, len(d))...), d...)
	return map[string]any{"id": b64(a.id), "rawId": b64(a.id), "type": "public-key", "response": map[string]any{
		"attestationObject": b64(o), "clientDataJSON": b64(a.client("webauthn.create", challenge)), "transports": []string{"internal"}}}
}

func (a *authenticator) sign(challenge string, flags byte) map[string]any {
	d, c := a.data(flags), a.client("webauthn.get", challenge)
	h := sha256.Sum256(c)
	sum := sha256.Sum256(append(append([]byte{}, d...), h[:]...))
	sig, _ := ecdsa.SignASN1(rand.Reader, a.key, sum[:])
	return map[string]any{"id": b64(a.id), "rawId": b64(a.id), "type": "public-key", "response": map[string]any{
		"authenticatorData": b64(d), "clientDataJSON": b64(c), "signature": b64(sig), "userHandle": b64([]byte(a.user))}}
}

func challengeOf(out map[string]any) string {
	return out["publicKey"].(map[string]any)["challenge"].(string)
}

func (p *person) addPasskey() *authenticator {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	a := &authenticator{key: key, id: []byte("key-" + p.me()), user: p.me(), origin: p.w.url}
	out := p.ok("POST", "/api/passkeys/register/begin", nil)
	p.ok("POST", "/api/passkeys/register/finish", map[string]any{"name": "phone", "credential": a.create(challengeOf(out))})
	return a
}

func TestPasskeys(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.URL = strings.Replace(c.URL, "127.0.0.1", "localhost", 1) })
	w.url = w.c.URL
	ann := w.signup("ann")
	bob := ann.hire("bob", "member")
	key, bobs := ann.addPasskey(), bob.addPasskey()

	in := w.person()
	asked := challengeOf(in.ok("POST", "/api/passkeys/login/begin", nil))
	in.ok("POST", "/api/passkeys/login/finish", map[string]any{"credential": key.sign(asked, 5)})
	in.no(400, "passkey_failed", "POST", "/api/passkeys/login/finish", map[string]any{"credential": key.sign(asked, 5)})
	if in.me() != ann.me() {
		t.Error("signed in as somebody else")
	}

	ann.ok("PATCH", "/api/org", map[string]any{"passkey_approvals": true})
	a := ann.box()
	id, other := ann.start(), ann.start()
	a.ready(id, "h")
	a.ready(other, "h")
	path := "/api/tasks/" + id + "/approve"
	ann.no(403, "passkey_needed", "POST", path, map[string]any{"head": "h"})
	begin := func(task, head string) string {
		return challengeOf(ann.ok("POST", "/api/passkeys/approve/begin", map[string]any{"task": task, "head": head}))
	}
	refuse := func(why, path string, body map[string]any) {
		t.Helper()
		if s, _ := ann.do("POST", path, body); s == 200 {
			t.Errorf("approved with %s", why)
		}
	}
	refuse("a passkey used for another task", path, map[string]any{"head": "h", "passkey": key.sign(begin(other, "h"), 5)})
	refuse("a passkey used for another version", path, map[string]any{"head": "h", "passkey": key.sign(begin(id, "older"), 5)})
	refuse("a reason the passkey did not cover", path, map[string]any{"head": "h", "override": "x", "passkey": key.sign(begin(id, "h"), 5)})
	refuse("no fingerprint", path, map[string]any{"head": "h", "passkey": key.sign(begin(id, "h"), 1)})
	refuse("somebody else's passkey", path, map[string]any{"head": "h", "passkey": bobs.sign(begin(id, "h"), 5)})
	refuse("a passkey used to sign in", path, map[string]any{"head": "h", "passkey": key.sign(challengeOf(ann.ok("POST", "/api/passkeys/login/begin", nil)), 5)})
	key.origin = "http://evil.test"
	refuse("a passkey used on another website", path, map[string]any{"head": "h", "passkey": key.sign(begin(id, "h"), 5)})
	key.origin = w.url
	good := key.sign(begin(id, "h"), 5)
	ann.ok("POST", path, map[string]any{"head": "h", "passkey": good})
	refuse("the same answer again", "/api/tasks/"+other+"/approve", map[string]any{"head": "h", "passkey": good})
	var ap core.Approval
	for _, c := range a.commands(0) {
		if c.Kind == "task.approve" {
			must(t, json.Unmarshal(c.Data, &ap))
		}
	}
	if p, err := core.VerifyProof(a.hubK, ap.Proof); err != nil || p.Method != "passkey" {
		t.Errorf("proof %+v %v", p, err)
	}
	bob.no(404, "not_found", "DELETE", "/api/passkeys/"+b64(key.id), nil)
	_, err := w.h.db.w.Exec(`update sessions set created=created-3600`)
	must(t, err)
	ann.no(403, "sign_in_again", "POST", "/api/passkeys/register/begin", nil)
}
