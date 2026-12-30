// Package client connects a single desktop identity to one LAN group.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/nacl/box"
	"tongpin.local/lan/internal/protocol"
)

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

func IsTerminal(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case "ended", "replaced", "missing", "version", "forbidden", "invalid", "taken", "full":
		return true
	}
	return false
}

var (
	offline   = &Error{"offline", "与群服务端的连接已断开。"}
	invalid   = &Error{"invalid", "请检查请求格式。"}
	unknown   = &Error{"unknown", "提交结果待核对，请勿重复提交。"}
	forbidden = &Error{"forbidden", "服务器身份已变更，请核对地址后重新加入。"}
	rawURL    = base64.RawURLEncoding.Strict()
	sharedLAN = netip.MustParsePrefix("100.64.0.0/10")
)

// Only canonical numeric origins can reach the network. No proxy settings,
// DNS lookup, URL path supplied by a caller or redirect can change the peer.
func ValidateOrigin(origin string) error {
	addr, ok := strings.CutPrefix(origin, "http://")
	ap, err := netip.ParseAddrPort(addr)
	ip := ap.Addr()
	if !ok || err != nil || addr != ap.String() || ap.Port() < 1024 || !ip.Is4() ||
		!(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedLAN.Contains(ip)) {
		return &Error{"invalid", "请输入局域网 IPv4 和端口，如 192.168.1.20:7799。"}
	}
	return nil
}

var direct = &http.Client{
	Transport:     &http.Transport{DisableCompression: true, IdleConnTimeout: 45 * time.Second, MaxResponseHeaderBytes: 16 << 10},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func NewSecret() (string, error) {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", err
	}
	return rawURL.EncodeToString(key[:]), nil
}

func decodeKey(key string) (*[32]byte, error) {
	raw, err := rawURL.DecodeString(key)
	if len(key) != 43 || err != nil || len(raw) != 32 {
		return nil, invalid
	}
	return (*[32]byte)(raw), nil
}

func PublicKey(secret string) (string, error) {
	key, err := decodeKey(secret)
	if err != nil {
		return "", err
	}
	pub, err := curve25519.X25519(key[:], curve25519.Basepoint)
	if err != nil {
		return "", invalid
	}
	return rawURL.EncodeToString(pub), nil
}

func MemberID(secret string) (string, error) {
	pub, err := PublicKey(secret)
	if err != nil {
		return "", err
	}
	id := sha256.Sum256([]byte(pub))
	return rawURL.EncodeToString(id[:]), nil
}

func request(ctx context.Context, method, url string, body []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, invalid
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := direct.Do(req)
	if err != nil {
		return nil, offline
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		return nil, offline
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, offline
	}
	return raw, nil
}

type serverInfo struct {
	Version   int
	ServerID  string
	PublicKey string
	Time      int64
}

func probe(ctx context.Context, origin string) (serverInfo, error) {
	if err := ValidateOrigin(origin); err != nil {
		return serverInfo{}, err
	}
	check, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	raw, err := request(check, http.MethodGet, origin+"/v1/info", nil, 4096)
	if ctx.Err() != nil {
		return serverInfo{}, ctx.Err()
	}
	if err != nil {
		return serverInfo{}, err
	}
	var info serverInfo
	if json.Unmarshal(raw, &info) != nil || info.Version != protocol.Version {
		return serverInfo{}, &Error{"version", "群服务端协议版本不匹配，请升级客户端。"}
	}
	pub, err := decodeKey(info.PublicKey)
	if err != nil || info.ServerID == "" || len(info.ServerID) > 128 || info.Time <= 0 || info.Time > 1<<53 {
		return serverInfo{}, offline
	}
	if _, err = curve25519.X25519(make([]byte, 32), pub[:]); err != nil {
		return serverInfo{}, offline
	}
	return info, nil
}

func Probe(ctx context.Context, origin string) (string, error) {
	info, err := probe(ctx, origin)
	return info.ServerID, err
}

// One server boot has one ephemeral box key. Never reuse it after a reconnect.
type endpoint struct {
	origin, roomID, public string
	shared                 [32]byte
	skew                   int64
}

func connect(ctx context.Context, id *Identity) (*endpoint, error) {
	secret, err := decodeKey(id.Secret)
	if err != nil {
		return nil, err
	}
	public, err := PublicKey(id.Secret)
	if err != nil {
		return nil, err
	}
	info, err := probe(ctx, id.Origin)
	if err != nil {
		return nil, err
	}
	if id.ServerID != "" && id.ServerID != info.ServerID {
		return nil, forbidden
	}
	id.ServerID = info.ServerID
	remote, _ := decodeKey(info.PublicKey)
	e := &endpoint{origin: id.Origin, roomID: id.RoomID, public: public, skew: info.Time - time.Now().UnixMilli()}
	box.Precompute(&e.shared, remote, secret)
	return e, nil
}

type envelope struct {
	ID    string `json:"id,omitempty"`
	Nonce string `json:"nonce"`
	Data  string `json:"data"`
}

func (e *endpoint) packet(transport, action string, data json.RawMessage) ([]byte, string, error) {
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	if len(data) > protocol.MaxHTTPPacket {
		return nil, "", invalid
	}
	body, err := json.Marshal(map[string]any{"id": e.public, "version": protocol.Version, "roomId": e.roomID, "time": time.Now().UnixMilli() + e.skew, "transport": transport, "action": action, "data": data})
	if err != nil {
		return nil, "", invalid
	}
	var nonce [24]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return nil, "", err
	}
	n := rawURL.EncodeToString(nonce[:])
	sealed := box.SealAfterPrecomputation(nil, body, &nonce, &e.shared)
	raw, err := json.Marshal(envelope{e.public, n, rawURL.EncodeToString(sealed)})
	if err != nil || len(raw) > protocol.MaxHTTPPacket || (action != "send" && action != "filePut" && action != "job.complete" && len(raw) > 128<<10) {
		return nil, "", invalid
	}
	return raw, n, nil
}

func (e *endpoint) open(raw []byte, requestNonce string, seq uint64) (json.RawMessage, error) {
	var env envelope
	if json.Unmarshal(raw, &env) != nil {
		return nil, offline
	}
	n, err := rawURL.DecodeString(env.Nonce)
	if err != nil || len(n) != 24 {
		return nil, offline
	}
	payload, err := rawURL.DecodeString(env.Data)
	if err != nil {
		return nil, offline
	}
	plain, ok := box.OpenAfterPrecomputation(nil, payload, (*[24]byte)(n), &e.shared)
	var result struct {
		Request       string
		Seq           uint64
		Value         json.RawMessage
		Code, Message string
	}
	if !ok || json.Unmarshal(plain, &result) != nil || result.Request != requestNonce || result.Seq != seq || len(result.Value) == 0 {
		return nil, offline
	}
	if result.Code != "" {
		return nil, &Error{result.Code, result.Message}
	}
	return result.Value, nil
}

func (e *endpoint) call(ctx context.Context, action string, data json.RawMessage) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	raw, nonce, err := e.packet("http", action, data)
	if err != nil {
		return nil, err
	}
	timeout := 25 * time.Second
	if action == "history.search" || action == "history.facets" {
		timeout = 2 * time.Minute
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, err := request(call, http.MethodPost, e.origin+"/v1/rpc", raw, 32<<20)
	var value json.RawMessage
	if err == nil {
		value, err = e.open(reply, nonce, 1)
	}
	if err == offline {
		if action == "send" || action == "create" {
			return nil, unknown
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return value, err
}
