// Package protocol authenticates the envelopes shared by HTTP and WebSocket.
// Group membership and authorization are checked by the server after Open.
package protocol

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/nacl/box"
)

const (
	// A 256 KiB chunk is base64url encoded both inside and outside the box.
	MaxHTTPPacket = 512 << 10
	windowMS      = 60_000
	maxNonces     = 65_536
)

var (
	rawURL    = base64.RawURLEncoding.Strict()
	errPacket = errors.New("invalid or expired request")
)

type envelope struct {
	ID    string `json:"id,omitempty"`
	Nonce string `json:"nonce"`
	Data  string `json:"data"`
}

// NewBox creates a fresh endpoint key for each server start. A restart
// invalidates old envelopes even though the in-memory replay cache is reset.
type Box struct {
	public  string
	secret  *[32]byte
	mu      sync.Mutex
	seen    map[[24]byte]int64
	sweepAt int64
}

func NewBox() (*Box, error) {
	public, secret, err := box.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Box{public: rawURL.EncodeToString(public[:]), secret: secret, seen: make(map[[24]byte]int64)}, nil
}

func (b *Box) PublicKey() string { return b.public }

type Request struct {
	MemberID, RoomID, Action string
	Data                     json.RawMessage

	nonce  string
	shared [32]byte
	seq    atomic.Uint64
}

// Expiry depends on the authenticated timestamp, including a client slightly ahead
// of the server. Never evict a still-valid nonce just to make room.
func (b *Box) accept(nonce [24]byte, at int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now().UnixMilli()
	if at < now-windowMS || at > now+windowMS {
		return false
	}
	if now >= b.sweepAt {
		for key, end := range b.seen {
			if end < now {
				delete(b.seen, key)
			}
		}
		b.sweepAt = now + 1000
	}
	if _, exists := b.seen[nonce]; exists || len(b.seen) >= maxNonces {
		return false
	}
	b.seen[nonce] = at + windowMS
	return true
}

// Open binds the public key, room, request time and transport to the body.
// The public key's canonical text is hashed exactly as in app/room.mjs.
func (b *Box) Open(raw []byte, transport string) (*Request, error) {
	var e envelope
	if len(raw) > MaxHTTPPacket || (transport != "http" && transport != "ws") || json.Unmarshal(raw, &e) != nil {
		return nil, errPacket
	}
	pub, err := rawURL.DecodeString(e.ID)
	if err != nil || len(pub) != 32 || rawURL.EncodeToString(pub) != e.ID {
		return nil, errPacket
	}
	n, err := rawURL.DecodeString(e.Nonce)
	if err != nil || len(n) != 24 || rawURL.EncodeToString(n) != e.Nonce {
		return nil, errPacket
	}
	data, err := rawURL.DecodeString(e.Data)
	if err != nil {
		return nil, errPacket
	}

	// Reject low-order peer keys before using NaCl's precomputation API.
	if _, err = curve25519.X25519(b.secret[:], pub); err != nil {
		return nil, errPacket
	}
	req := &Request{nonce: e.Nonce}
	box.Precompute(&req.shared, (*[32]byte)(pub), b.secret)
	plain, ok := box.OpenAfterPrecomputation(nil, data, (*[24]byte)(n), &req.shared)
	if !ok {
		return nil, errPacket
	}
	var body struct {
		Version   int             `json:"version"`
		ID        string          `json:"id"`
		Transport string          `json:"transport"`
		RoomID    string          `json:"roomId"`
		Action    string          `json:"action"`
		Time      int64           `json:"time"`
		Data      json.RawMessage `json:"data"`
	}
	if json.Unmarshal(plain, &body) != nil || body.Version != Version || body.ID != e.ID ||
		body.Transport != transport || body.Action == "" || (body.Action == "subscribe") != (transport == "ws") ||
		(len(raw) > 128<<10 && body.Action != "send" && body.Action != "filePut" && body.Action != "job.complete") ||
		!b.accept([24]byte(n), body.Time) {
		return nil, errPacket
	}
	id := sha256.Sum256([]byte(e.ID))
	req.MemberID = rawURL.EncodeToString(id[:])
	req.RoomID, req.Action, req.Data = body.RoomID, body.Action, body.Data
	return req, nil
}

// Seal is called by one writer per connection. Each response is bound to
// the original request nonce and its position within that subscription.
func (r *Request) Seal(value any, code, message string) ([]byte, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	plain, err := json.Marshal(struct {
		Request string `json:"request"`
		Seq     uint64 `json:"seq"`
		Value   any    `json:"value"`
		Code    string `json:"code,omitempty"`
		Message string `json:"message,omitempty"`
	}{r.nonce, r.seq.Add(1), value, code, message})
	if err != nil {
		return nil, err
	}
	ciphertext := box.SealAfterPrecomputation(nil, plain, &nonce, &r.shared)
	return json.Marshal(envelope{Nonce: rawURL.EncodeToString(nonce[:]), Data: rawURL.EncodeToString(ciphertext)})
}
