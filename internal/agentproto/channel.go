// Package agentproto is the hub ↔ farranest-agent channel (ARCHITECTURE.md,
// "Hub ↔ agent channel"): a signed X25519 handshake with pinned ed25519
// identities, HKDF-SHA256 session keys and ChaCha20-Poly1305 frames with a
// strict counter, so a replayed, reordered or altered frame ends the session.
package agentproto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// Transport moves whole messages: a WebSocket, or length-prefixed frames on
// the local Unix socket.
type Transport interface {
	ReadMessage() ([]byte, error)
	WriteMessage([]byte) error
	Close() error
}

const (
	proto      = "farranest-agent-v1"
	maxMessage = 8 << 20
)

var (
	ErrBadSignature = errors.New("agentproto: invalid signature")
	ErrUnknownPeer  = errors.New("agentproto: peer key not recognised")
	ErrFrame        = errors.New("agentproto: frame altered, repeated or out of order")
)

// Fingerprint is how a key is shown to people: "ed25519:" + base64 of SHA-256, first 16 bytes.
func Fingerprint(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return "ed25519:" + base64.RawURLEncoding.EncodeToString(h[:16])
}

// EncodeKey / DecodeKey write a public key as "ed25519:<base64 of the 32 bytes>".
func EncodeKey(pub ed25519.PublicKey) string {
	return "ed25519:" + base64.RawURLEncoding.EncodeToString(pub)
}

func DecodeKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(trimPrefix(s, "ed25519:"))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("agentproto: invalid public key")
	}
	return ed25519.PublicKey(b), nil
}

func trimPrefix(s, p string) string {
	if len(s) >= len(p) && s[:len(p)] == p {
		return s[len(p):]
	}
	return s
}

// ClientHello is sent in clear by the agent; Inventory lets the hub name a
// pending machine. The enrollment token is not in it: TokenFollows says it
// comes as the first encrypted frame, so someone reading a ws:// connection
// cannot take it. Token is what Accept hands the caller, from that frame or,
// from agents built before TokenFollows existed, from the hello itself.
type ClientHello struct {
	Proto        string    `json:"proto"`
	Key          []byte    `json:"key"` // ed25519 public key
	Eph          []byte    `json:"eph"` // X25519 ephemeral public key
	Nonce        []byte    `json:"nonce"`
	Token        string    `json:"token,omitempty"`
	TokenFollows bool      `json:"tokenFollows,omitempty"`
	Inventory    Inventory `json:"inventory"`
}

type ServerHello struct {
	Key   []byte `json:"key"`
	Eph   []byte `json:"eph"`
	Nonce []byte `json:"nonce"`
	Sig   []byte `json:"sig"` // hub signs transcript(clientHello, eph, nonce)
}

type ClientFinish struct {
	Sig []byte `json:"sig"` // agent signs transcript(clientHello, serverHello without sig)
}

func transcript(role string, parts ...[]byte) []byte {
	var b bytes.Buffer
	b.WriteString(proto + "|" + role)
	for _, p := range parts {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(p)))
		b.Write(n[:])
		b.Write(p)
	}
	return b.Bytes()
}

// Session is an established, encrypted channel. Send is safe for concurrent use.
type Session struct {
	T       Transport
	PeerKey ed25519.PublicKey
	Hello   ClientHello // the agent's hello (hub side) — inventory and token
	send    cipherState
	recv    cipherState
	sendMu  sync.Mutex
}

type cipherState struct {
	aead interface {
		Seal(dst, nonce, plaintext, ad []byte) []byte
		Open(dst, nonce, ciphertext, ad []byte) ([]byte, error)
	}
	n uint64
}

func newCipher(key []byte) cipherState {
	a, _ := chacha20poly1305.New(key)
	return cipherState{aead: a}
}

func deriveKeys(shared, nc, ns []byte) (c2s, s2c []byte) {
	salt := append(append([]byte{}, nc...), ns...)
	c2s = make([]byte, 32)
	s2c = make([]byte, 32)
	io.ReadFull(hkdf.New(sha256.New, shared, salt, []byte(proto+" c2s")), c2s)
	io.ReadFull(hkdf.New(sha256.New, shared, salt, []byte(proto+" s2c")), s2c)
	return
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func writeJSON(t Transport, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return t.WriteMessage(b)
}

func readJSON(t Transport, v any) ([]byte, error) {
	b, err := t.ReadMessage()
	if err != nil {
		return nil, err
	}
	if len(b) > maxMessage {
		return nil, errors.New("agentproto: message too large")
	}
	return b, json.Unmarshal(b, v)
}

// Dial runs the agent side. hubKey is the pinned hub key; nil means "pin
// whatever the hub presents" (trust on first use, only for the local Unix
// socket, which the filesystem already protects). It returns the hub key so
// the caller can pin it. A token is sent only after the hub has proved its
// key, encrypted.
func Dial(t Transport, priv ed25519.PrivateKey, hubKey ed25519.PublicKey, token string, inv Inventory) (*Session, error) {
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	ch := ClientHello{Proto: proto, Key: priv.Public().(ed25519.PublicKey), Eph: eph.PublicKey().Bytes(), Nonce: randBytes(32), TokenFollows: token != "", Inventory: inv}
	chBytes, _ := json.Marshal(ch)
	if err := t.WriteMessage(chBytes); err != nil {
		return nil, err
	}
	var sh ServerHello
	if _, err := readJSON(t, &sh); err != nil {
		return nil, err
	}
	if len(sh.Key) != ed25519.PublicKeySize {
		return nil, ErrUnknownPeer
	}
	if hubKey != nil && !bytes.Equal(hubKey, sh.Key) {
		return nil, fmt.Errorf("%w: the hub presents %s but %s was expected", ErrUnknownPeer, Fingerprint(sh.Key), Fingerprint(hubKey))
	}
	if !ed25519.Verify(sh.Key, transcript("server", chBytes, sh.Eph, sh.Nonce), sh.Sig) {
		return nil, ErrBadSignature
	}
	sig := ed25519.Sign(priv, transcript("client", chBytes, sh.Key, sh.Eph, sh.Nonce))
	if err := writeJSON(t, ClientFinish{Sig: sig}); err != nil {
		return nil, err
	}
	peerEph, err := ecdh.X25519().NewPublicKey(sh.Eph)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(peerEph)
	if err != nil {
		return nil, err
	}
	c2s, s2c := deriveKeys(shared, ch.Nonce, sh.Nonce)
	s := &Session{T: t, PeerKey: ed25519.PublicKey(sh.Key), send: newCipher(c2s), recv: newCipher(s2c)}
	if token != "" {
		if err := s.Send([]byte(token)); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Accept runs the hub side. It returns the session once both signatures
// verify; deciding whether the agent's key is trusted is the caller's job
// (pinned key, enrollment token, local socket or pending approval).
func Accept(t Transport, priv ed25519.PrivateKey) (*Session, error) {
	chBytes, err := t.ReadMessage()
	if err != nil {
		return nil, err
	}
	var ch ClientHello
	if err := json.Unmarshal(chBytes, &ch); err != nil || ch.Proto != proto || len(ch.Key) != ed25519.PublicKeySize {
		return nil, errors.New("agentproto: invalid handshake")
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	sh := ServerHello{Key: priv.Public().(ed25519.PublicKey), Eph: eph.PublicKey().Bytes(), Nonce: randBytes(32)}
	sh.Sig = ed25519.Sign(priv, transcript("server", chBytes, sh.Eph, sh.Nonce))
	if err := writeJSON(t, sh); err != nil {
		return nil, err
	}
	var cf ClientFinish
	if _, err := readJSON(t, &cf); err != nil {
		return nil, err
	}
	if !ed25519.Verify(ch.Key, transcript("client", chBytes, sh.Key, sh.Eph, sh.Nonce), cf.Sig) {
		return nil, ErrBadSignature
	}
	peerEph, err := ecdh.X25519().NewPublicKey(ch.Eph)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(peerEph)
	if err != nil {
		return nil, err
	}
	c2s, s2c := deriveKeys(shared, ch.Nonce, sh.Nonce)
	s := &Session{T: t, PeerKey: ed25519.PublicKey(ch.Key), Hello: ch, send: newCipher(s2c), recv: newCipher(c2s)}
	if ch.TokenFollows {
		tok, err := s.Recv()
		if err != nil {
			return nil, err
		}
		s.Hello.Token = string(tok)
	}
	return s, nil
}

func nonceFor(n uint64) []byte {
	b := make([]byte, chacha20poly1305.NonceSize)
	binary.BigEndian.PutUint64(b[4:], n)
	return b
}

// Send encrypts one frame: 8-byte counter, then ciphertext bound to it.
func (s *Session) Send(plain []byte) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	n := s.send.n
	s.send.n++
	ctr := make([]byte, 8)
	binary.BigEndian.PutUint64(ctr, n)
	return s.T.WriteMessage(s.send.aead.Seal(ctr, nonceFor(n), plain, ctr))
}

// Recv decrypts the next frame. Frames must arrive with exactly the next
// counter: an old (replayed), skipped or altered frame is an error.
func (s *Session) Recv() ([]byte, error) {
	b, err := s.T.ReadMessage()
	if err != nil {
		return nil, err
	}
	return s.open(b)
}

func (s *Session) open(b []byte) ([]byte, error) {
	if len(b) < 8+chacha20poly1305.Overhead {
		return nil, ErrFrame
	}
	n := binary.BigEndian.Uint64(b[:8])
	if n != s.recv.n {
		return nil, ErrFrame
	}
	plain, err := s.recv.aead.Open(nil, nonceFor(n), b[8:], b[:8])
	if err != nil {
		return nil, ErrFrame
	}
	s.recv.n++
	return plain, nil
}

func (s *Session) SendMsg(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.Send(b)
}

func (s *Session) RecvMsg() (Message, error) {
	var m Message
	b, err := s.Recv()
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

func (s *Session) Close() error { return s.T.Close() }

// CloseNow closes without the goodbye of a WebSocket, which waits several
// seconds for a peer that may be gone.
func (s *Session) CloseNow() {
	if t, ok := s.T.(*WSTransport); ok {
		t.C.CloseNow()
		return
	}
	s.T.Close()
}

// --- local Unix socket framing ---

// StreamTransport frames messages on a byte stream with a 4-byte length.
type StreamTransport struct {
	RW interface {
		io.ReadWriteCloser
	}
	wmu sync.Mutex
}

func (t *StreamTransport) ReadMessage() ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(t.RW, h[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n > maxMessage {
		return nil, errors.New("agentproto: message too large")
	}
	b := make([]byte, n)
	_, err := io.ReadFull(t.RW, b)
	return b, err
}

func (t *StreamTransport) WriteMessage(b []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(b)))
	if _, err := t.RW.Write(h[:]); err != nil {
		return err
	}
	_, err := t.RW.Write(b)
	return err
}

func (t *StreamTransport) Close() error { return t.RW.Close() }
