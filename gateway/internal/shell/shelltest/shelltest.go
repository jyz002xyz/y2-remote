// Package shelltest has what tests of terminals need: a passkey in software, and a terminal without a shell.
package shelltest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
)

// Passkey answers challenges like the passkey of a device. Its fields can be changed to make wrong answers.
type Passkey struct {
	ID         []byte
	Key        *ecdsa.PrivateKey
	Public     []byte // as the store has it
	RPID       string
	Origin     string
	UserHandle []byte
	Flags      byte // 0x05: user present and verified
}

// NewPasskey adds a passkey called name to the store.
func NewPasskey(t testing.TB, st *auth.Store, rpID, origin, name string) *Passkey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := k.PublicKey.Bytes() // 4, x, y
	if err != nil {
		t.Fatal(err)
	}
	cose := []byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20} // EC2, ES256, P-256
	cose = append(cose, point[1:33]...)
	cose = append(cose, 0x22, 0x58, 0x20)
	cose = append(cose, point[33:]...)
	p := &Passkey{ID: []byte("credential " + name), Key: k, Public: cose, RPID: rpID, Origin: origin, UserHandle: st.UserID(), Flags: 0x05}
	if err := st.Add(auth.Record{Credential: webauthn.Credential{ID: p.ID, PublicKey: cose}, Label: name, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return p
}

// EncodedID is the ID as it is written in files and requests.
func (p *Passkey) EncodedID() string { return auth.EncodeID(p.ID) }

// Answer signs the challenge in options (of navigator.credentials.get).
func (p *Passkey) Answer(t testing.TB, options json.RawMessage) json.RawMessage {
	t.Helper()
	var o struct {
		PublicKey struct {
			Challenge        string `json:"challenge"`
			UserVerification string `json:"userVerification"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(options, &o); err != nil || o.PublicKey.Challenge == "" {
		t.Fatalf("no challenge in %s (%v)", options, err)
	}
	if o.PublicKey.UserVerification != "required" {
		t.Errorf("user verification %q", o.PublicKey.UserVerification)
	}
	client := fmt.Sprintf(`{"type":"webauthn.get","challenge":%q,"origin":%q}`, o.PublicKey.Challenge, p.Origin)
	rp, ch := sha256.Sum256([]byte(p.RPID)), sha256.Sum256([]byte(client))
	data := append(rp[:], p.Flags, 0, 0, 0, 0)
	digest := sha256.Sum256(append(bytes.Clone(data), ch[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, p.Key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	b, err := json.Marshal(map[string]any{"id": b64(p.ID), "rawId": b64(p.ID), "type": "public-key", "response": map[string]any{
		"clientDataJSON": b64([]byte(client)), "authenticatorData": b64(data), "signature": b64(sig), "userHandle": b64(p.UserHandle)}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Echo is a Starter whose terminal prints what is typed. Typing "exit" ends it.
type Echo struct {
	mu      sync.Mutex
	Started int
	Sizes   []shell.Size
}

type echoTerminal struct {
	e *Echo
	r *io.PipeReader
	w *io.PipeWriter
}

// Start implements shell.Starter.
func (e *Echo) Start(z shell.Size) (shell.Terminal, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.Started++
	e.Sizes = append(e.Sizes, z)
	r, w := io.Pipe()
	return &echoTerminal{e, r, w}, e.Started > 1, nil
}

// Keeps implements shell.Starter.
func (e *Echo) Keeps() bool { return true }

// Seen returns how many terminals were started, and the sizes they were given.
func (e *Echo) Seen() (int, []shell.Size) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.Started, append([]shell.Size(nil), e.Sizes...)
}

func (t *echoTerminal) Read(p []byte) (int, error) { return t.r.Read(p) }

func (t *echoTerminal) Write(p []byte) (int, error) {
	if string(p) == "exit" {
		_ = t.w.Close()
		return len(p), nil
	}
	return t.w.Write(p)
}

func (t *echoTerminal) Close() error {
	_ = t.w.Close()
	return t.r.Close()
}

func (t *echoTerminal) Resize(z shell.Size) error {
	t.e.mu.Lock()
	defer t.e.mu.Unlock()
	t.e.Sizes = append(t.e.Sizes, z)
	return nil
}
