package agentproto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

// chanT is an in-memory transport whose frames the test can intercept.
type chanT struct {
	in  chan []byte
	out chan []byte
}

func (t *chanT) ReadMessage() ([]byte, error) {
	b, ok := <-t.in
	if !ok {
		return nil, errors.New("closed")
	}
	return b, nil
}
func (t *chanT) WriteMessage(b []byte) error { t.out <- append([]byte(nil), b...); return nil }
func (t *chanT) Close() error                { return nil }

func chanPair() (agent, hub *chanT) {
	a2h, h2a := make(chan []byte, 16), make(chan []byte, 16)
	return &chanT{in: h2a, out: a2h}, &chanT{in: a2h, out: h2a}
}

func key(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

type dialRes struct {
	s   *Session
	err error
}

// handshake runs Dial and Accept over tA/tH.
func handshake(t *testing.T, tA, tH Transport, agentKey, hubKey ed25519.PrivateKey, pin ed25519.PublicKey) (*Session, *Session, error, error) {
	t.Helper()
	ch := make(chan dialRes, 1)
	go func() {
		s, err := Dial(tA, agentKey, pin, "farranestenr_test", Inventory{Hostname: "atlas", OS: "linux"})
		if err != nil {
			tA.Close()
		}
		ch <- dialRes{s, err}
	}()
	hs, herr := Accept(tH, hubKey)
	var r dialRes
	select {
	case r = <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("handshake hung")
	}
	return r.s, hs, r.err, herr
}

func TestHandshakeOverPipeRoundTrip(t *testing.T) {
	ca, ch := net.Pipe()
	tA, tH := &StreamTransport{RW: ca}, &StreamTransport{RW: ch}
	ak, hk := key(t), key(t)
	as, hs, aerr, herr := handshake(t, tA, tH, ak, hk, hk.Public().(ed25519.PublicKey))
	if aerr != nil || herr != nil {
		t.Fatalf("handshake: agent=%v hub=%v", aerr, herr)
	}
	if !bytes.Equal(hs.PeerKey, ak.Public().(ed25519.PublicKey)) || !bytes.Equal(as.PeerKey, hk.Public().(ed25519.PublicKey)) {
		t.Fatal("peer keys not exchanged")
	}
	if hs.Hello.Token != "farranestenr_test" || hs.Hello.Inventory.Hostname != "atlas" {
		t.Fatalf("hub did not get the hello: %+v", hs.Hello)
	}
	// Both directions, several frames each (counters advance).
	go func() {
		for i := 0; i < 3; i++ {
			as.SendMsg(Msg("metrics", map[string]int{"i": i}))
		}
	}()
	for i := 0; i < 3; i++ {
		m, err := hs.RecvMsg()
		if err != nil || m.Type != "metrics" {
			t.Fatalf("hub recv %d: %v %+v", i, err, m)
		}
		var d map[string]int
		json.Unmarshal(m.Data, &d)
		if d["i"] != i {
			t.Fatalf("frame %d out of order: %v", i, d)
		}
	}
	go hs.SendMsg(Message{Type: "cmd", ID: "1", Name: "units.status"})
	m, err := as.RecvMsg()
	if err != nil || m.Name != "units.status" {
		t.Fatalf("agent recv: %v %+v", err, m)
	}
}

func TestAgentRejectsUnpinnedHub(t *testing.T) {
	ca, ch := net.Pipe()
	ak, hk, other := key(t), key(t), key(t)
	_, _, aerr, herr := handshake(t, &StreamTransport{RW: ca}, &StreamTransport{RW: ch}, ak, hk, other.Public().(ed25519.PublicKey))
	if !errors.Is(aerr, ErrUnknownPeer) {
		t.Fatalf("agent should refuse a hub with another key, got %v", aerr)
	}
	if herr == nil {
		t.Fatal("hub must not end up with a session")
	}
}

// An agent that claims one public key but signs with another is refused.
func TestHubRejectsAgentSigningWithAnotherKey(t *testing.T) {
	tA, tH := chanPair()
	claimed, real, hk := key(t), key(t), key(t)
	done := make(chan error, 1)
	go func() {
		_, err := Accept(tH, hk)
		done <- err
	}()
	eph, _ := ecdh.X25519().GenerateKey(rand.Reader)
	hello := ClientHello{Proto: proto, Key: claimed.Public().(ed25519.PublicKey), Eph: eph.PublicKey().Bytes(), Nonce: randBytes(32)}
	hb, _ := json.Marshal(hello)
	tA.WriteMessage(hb)
	var sh ServerHello
	if _, err := readJSON(tA, &sh); err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(real, transcript("client", hb, sh.Key, sh.Eph, sh.Nonce))
	writeJSON(tA, ClientFinish{Sig: sig})
	if err := <-done; !errors.Is(err, ErrBadSignature) {
		t.Fatalf("want ErrBadSignature, got %v", err)
	}
}

// A hub that signs with a key other than the one it presents is refused too.
func TestAgentRejectsForgedHubSignature(t *testing.T) {
	tA, tH := chanPair()
	ak, presented, real := key(t), key(t), key(t)
	ch := make(chan error, 1)
	go func() {
		_, err := Dial(tA, ak, presented.Public().(ed25519.PublicKey), "", Inventory{})
		ch <- err
	}()
	hb, _ := tH.ReadMessage()
	eph, _ := ecdh.X25519().GenerateKey(rand.Reader)
	sh := ServerHello{Key: presented.Public().(ed25519.PublicKey), Eph: eph.PublicKey().Bytes(), Nonce: randBytes(32)}
	sh.Sig = ed25519.Sign(real, transcript("server", hb, sh.Eph, sh.Nonce))
	writeJSON(tH, sh)
	if err := <-ch; !errors.Is(err, ErrBadSignature) {
		t.Fatalf("want ErrBadSignature, got %v", err)
	}
}

func established(t *testing.T) (as, hs *Session, tA, tH *chanT) {
	t.Helper()
	tA, tH = chanPair()
	ak, hk := key(t), key(t)
	as, hs, aerr, herr := handshake(t, tA, tH, ak, hk, hk.Public().(ed25519.PublicKey))
	if aerr != nil || herr != nil {
		t.Fatalf("handshake: %v %v", aerr, herr)
	}
	return
}

func TestReplayedAndReorderedFramesRejected(t *testing.T) {
	as, hs, _, tH := established(t)
	// The hub reads raw frames straight from its inbound channel so the test
	// can replay and reorder them.
	as.Send([]byte("one"))
	f1 := <-tH.in
	if p, err := hs.open(f1); err != nil || string(p) != "one" {
		t.Fatalf("first frame: %q %v", p, err)
	}
	if _, err := hs.open(f1); !errors.Is(err, ErrFrame) {
		t.Fatalf("replay accepted: %v", err)
	}
	as.Send([]byte("two"))
	as.Send([]byte("three"))
	f2, f3 := <-tH.in, <-tH.in
	if _, err := hs.open(f3); !errors.Is(err, ErrFrame) {
		t.Fatalf("skipped frame accepted: %v", err)
	}
	if p, err := hs.open(f2); err != nil || string(p) != "two" {
		t.Fatalf("in-order frame after a rejected one: %q %v", p, err)
	}
}

func TestTamperedFrameRejected(t *testing.T) {
	as, hs, _, tH := established(t)
	as.Send([]byte("restart ollama"))
	f := <-tH.in
	bad := append([]byte(nil), f...)
	bad[len(bad)-1] ^= 0x01
	if _, err := hs.open(bad); !errors.Is(err, ErrFrame) {
		t.Fatalf("tampered ciphertext accepted: %v", err)
	}
	hdr := append([]byte(nil), f...)
	hdr[7] ^= 0x01 // counter is authenticated data
	if _, err := hs.open(hdr); !errors.Is(err, ErrFrame) {
		t.Fatalf("tampered counter accepted: %v", err)
	}
	if _, err := hs.open(f[:10]); !errors.Is(err, ErrFrame) {
		t.Fatalf("short frame accepted: %v", err)
	}
	if p, err := hs.open(f); err != nil || string(p) != "restart ollama" {
		t.Fatalf("original frame after tamper attempts: %q %v", p, err)
	}
}

// Each direction has its own key: a frame the hub sent can't be reflected
// back to it as if the agent had sent it.
func TestReflectedFrameRejected(t *testing.T) {
	as, hs, tA, _ := established(t)
	hs.Send([]byte("hub says"))
	f := <-tA.in
	if _, err := hs.open(f); !errors.Is(err, ErrFrame) {
		t.Fatalf("reflected frame accepted: %v", err)
	}
	if p, err := as.open(f); err != nil || string(p) != "hub says" {
		t.Fatalf("agent should read it: %q %v", p, err)
	}
}

func TestKeyEncoding(t *testing.T) {
	k := key(t).Public().(ed25519.PublicKey)
	back, err := DecodeKey(EncodeKey(k))
	if err != nil || !bytes.Equal(back, k) {
		t.Fatalf("round trip: %v", err)
	}
	if _, err := DecodeKey("ed25519:short"); err == nil {
		t.Fatal("short key accepted")
	}
}

// recT keeps a copy of everything written through it.
type recT struct {
	Transport
	mu    sync.Mutex
	wrote [][]byte
}

func (r *recT) WriteMessage(b []byte) error {
	r.mu.Lock()
	r.wrote = append(r.wrote, append([]byte(nil), b...))
	r.mu.Unlock()
	return r.Transport.WriteMessage(b)
}

func (r *recT) sawToken() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.wrote {
		if bytes.Contains(b, []byte("farranestenr_test")) {
			return true
		}
	}
	return false
}

// The enrollment token never crosses the wire in clear, and a hub that does
// not hold the pinned key never gets it at all.
func TestTokenNotSentBeforePinnedHubVerified(t *testing.T) {
	ak, hk, other := key(t), key(t), key(t)

	ca, ch := net.Pipe()
	tA := &recT{Transport: &StreamTransport{RW: ca}}
	_, hs, aerr, herr := handshake(t, tA, &StreamTransport{RW: ch}, ak, hk, hk.Public().(ed25519.PublicKey))
	if aerr != nil || herr != nil {
		t.Fatalf("handshake: agent=%v hub=%v", aerr, herr)
	}
	if hs.Hello.Token != "farranestenr_test" {
		t.Fatalf("hub did not get the token: %q", hs.Hello.Token)
	}
	if tA.sawToken() {
		t.Fatal("the token went over the wire in clear")
	}

	ca, ch = net.Pipe()
	tA = &recT{Transport: &StreamTransport{RW: ca}}
	_, _, aerr, _ = handshake(t, tA, &StreamTransport{RW: ch}, ak, hk, other.Public().(ed25519.PublicKey))
	if !errors.Is(aerr, ErrUnknownPeer) {
		t.Fatalf("agent should refuse a hub with another key, got %v", aerr)
	}
	tA.mu.Lock()
	n := len(tA.wrote)
	tA.mu.Unlock()
	if n != 1 || tA.sawToken() {
		t.Fatalf("agent wrote %d messages to an unverified hub (token seen: %v)", n, tA.sawToken())
	}
}

// Agents built before TokenFollows send the token in the hello; the hub
// still reads it there.
func TestAcceptReadsTokenFromOldHello(t *testing.T) {
	tA, tH := chanPair()
	ak, hk := key(t), key(t)
	eph, _ := ecdh.X25519().GenerateKey(rand.Reader)
	hello, _ := json.Marshal(ClientHello{Proto: proto, Key: ak.Public().(ed25519.PublicKey), Eph: eph.PublicKey().Bytes(), Nonce: randBytes(32), Token: "old"})
	go func() {
		tA.WriteMessage(hello)
		var sh ServerHello
		readJSON(tA, &sh)
		writeJSON(tA, ClientFinish{Sig: ed25519.Sign(ak, transcript("client", hello, sh.Key, sh.Eph, sh.Nonce))})
	}()
	hs, err := Accept(tH, hk)
	if err != nil || hs.Hello.Token != "old" {
		t.Fatalf("Accept: %v, token %q", err, hs.Hello.Token)
	}
}
