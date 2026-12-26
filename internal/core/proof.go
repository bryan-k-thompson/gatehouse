package core

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Proof is what the hub signs when a signed-in person approves a commit. The runner trusts nothing else:
// not the command's Actor, not the hub's word. It must check every field against its own facts:
// Runner is itself, Task and Head are the task and its head right now, Override matches, and ID was never used before.
type Proof struct {
	ID       string    `json:"id"` // unique per press of Approve
	Runner   string    `json:"runner"`
	Task     string    `json:"task"`
	Head     string    `json:"head"`
	Override string    `json:"override,omitempty"`
	User     string    `json:"user"`
	Name     string    `json:"name"`
	Method   string    `json:"method"` // session | passkey
	At       time.Time `json:"at"`
}

// The exact signed bytes are proofPrefix followed by the JSON in the first half of the proof.
const proofPrefix = "gatehouse approval v1\n"

var b64 = base64.RawURLEncoding.Strict()

// Sign returns base64url(json) + "." + base64url(signature).
func (p Proof) Sign(key ed25519.PrivateKey) string {
	body, _ := json.Marshal(p)
	sig := ed25519.Sign(key, append([]byte(proofPrefix), body...))
	return b64.EncodeToString(body) + "." + b64.EncodeToString(sig)
}

// VerifyProof checks the signature against the hub key pinned at join (base64url of the 32-byte public key).
func VerifyProof(hubKey, proof string) (Proof, error) {
	bad := errors.New("this approval was not signed by the hub this machine joined")
	key, err := b64.DecodeString(hubKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return Proof{}, errors.New("the hub key saved on this machine is damaged; connect the machine again")
	}
	left, right, ok := strings.Cut(proof, ".")
	if !ok {
		return Proof{}, bad
	}
	body, err1 := b64.DecodeString(left)
	sig, err2 := b64.DecodeString(right)
	if err1 != nil || err2 != nil || !ed25519.Verify(key, append([]byte(proofPrefix), body...), sig) {
		return Proof{}, bad
	}
	var p Proof
	if json.Unmarshal(body, &p) != nil || p.ID == "" || p.Runner == "" || p.Task == "" || p.Head == "" || p.User == "" {
		return Proof{}, bad
	}
	return p, nil
}

// HubKey is the text form of a public key, as given to a runner when it joins.
func HubKey(pub ed25519.PublicKey) string { return b64.EncodeToString(pub) }
