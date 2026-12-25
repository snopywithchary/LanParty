package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tongpin.local/lan/internal/protocol"
)

func TestFixedLANRoutes(t *testing.T) {
	for _, address := range []string{"http://127.0.0.1:7799", "http://10.0.0.1:1024", "http://172.17.0.2:65535", "http://192.168.1.1:7799", "http://100.64.0.1:7799"} {
		if err := ValidateOrigin(address); err != nil {
			t.Fatal(address, err)
		}
	}
	for _, address := range []string{"", "ws://127.0.0.1:7799", "http://127.0.0.1", "http://127.0.0.1:80", "http://localhost:7799", "http://user@127.0.0.1:7799", "http://127.0.0.1:7799/private", "http://127.0.0.1:7799?a=b", "http://127.0.0.1:7799#group", "http://0.0.0.0:7799", "http://8.8.8.8:7799", "http://127.0.0.1:07799", "http://[::1]:7799"} {
		if err := ValidateOrigin(address); err == nil {
			t.Fatal("accepted unsafe origin", address)
		}
	}
	var reached atomic.Bool
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer sink.Close()
	source := httptest.NewServer(http.RedirectHandler(sink.URL, http.StatusTemporaryRedirect))
	defer source.Close()
	if _, err := Probe(t.Context(), source.URL); err == nil || reached.Load() {
		t.Fatal("followed redirect")
	}
	c := new(Client)
	for _, action := range []string{"create", "join", "subscribe", "worker.heartbeat", "job.claim", "file://x", sink.URL, "/v1/info"} {
		_, err := c.Call(t.Context(), action, nil)
		checkCode(t, err, "invalid")
	}
}

func TestRejectV1Server(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"version": 1})
	}))
	defer s.Close()
	_, err := Probe(t.Context(), s.URL)
	checkCode(t, err, "version")
}

func TestBoundRequestsAndLostReceipt(t *testing.T) {
	server, err := protocol.NewBox()
	if err != nil {
		t.Fatal(err)
	}
	var posts, lookups atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/info" {
			json.NewEncoder(w).Encode(map[string]any{"version": protocol.Version, "serverId": "first", "time": time.Now().Add(5 * time.Minute).UnixMilli(), "publicKey": server.PublicKey()})
			return
		}
		if r.URL.Path != "/v1/rpc" || r.Method != "POST" {
			t.Error("unexpected route")
			w.WriteHeader(400)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req, err := server.Open(raw, "http")
		if err != nil || req.RoomID != "1234567890" {
			t.Error("bad envelope")
			w.WriteHeader(400)
			return
		}
		switch req.Action {
		case "send":
			posts.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "receipt":
			lookups.Add(1)
			var p struct{ RequestID string }
			json.Unmarshal(req.Data, &p)
			var result any
			switch p.RequestID {
			case "request-0000000001":
				result = map[string]any{"id": "original", "text": "成功", "requestId": p.RequestID, "cursor": "1"}
			case "request-0000000003":
				result = map[string]any{"id": "original", "text": "不同内容", "requestId": p.RequestID, "cursor": "2"}
			}
			reply, err := req.Seal(result, "", "")
			if err != nil {
				t.Error(err)
				return
			}
			w.Write(reply)
		default:
			t.Error("unexpected action", req.Action)
		}
	}))
	defer s.Close()
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	id := Identity{Secret: secret, Origin: s.URL, RoomID: "1234567890"}
	e, err := connect(t.Context(), &id)
	if err != nil {
		t.Fatal(err)
	}
	if e.skew < time.Minute.Milliseconds()*4 {
		t.Fatal("ignored clock offset")
	}
	e.skew = 0
	client := &Client{id: id, current: e}
	for i, code := range []string{"", "unknown", "conflict"} {
		req := map[string]any{"text": "成功", "requestId": fmt.Sprintf("request-%010d", i+1)}
		reply, err := client.Call(t.Context(), "send", encode(req))
		if code != "" {
			checkCode(t, err, code)
		} else if err != nil || !bytes.Contains(reply, []byte("original")) {
			t.Fatal(err)
		}
	}
	if posts.Load() != 3 || lookups.Load() != 3 {
		t.Fatal("must never submit twice", posts.Load(), lookups.Load())
	}
	raw, n, err := e.packet("ws", "subscribe", nil)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := server.Open(raw, "ws")
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := MemberID(secret)
	if uid != sub.MemberID {
		t.Fatal("changed public identity")
	}
	reply, err := sub.Seal(true, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.open(reply, n, 1); err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct {
		nonce string
		seq   uint64
	}{{n, 2}, {"mismatch", 1}} {
		if _, err = e.open(reply, pair.nonce, pair.seq); err == nil {
			t.Fatal("accepted unrelated reply")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = client.Call(ctx, "poll", nil); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestLocalTasksNeverUseLAN(t *testing.T) {
	c := &Client{}
	for _, op := range []string{"operation.status", "operation.withdraw"} {
		data := json.RawMessage(`{"id":"request","targetUid":"assistant"}`)
		if _, err := c.Call(t.Context(), op, data); err != invalid {
			t.Errorf("member call accepted %s: %v", op, err)
		}
		if _, err := c.Assistant(t.Context(), "binding", op, data); err != invalid {
			t.Errorf("assistant call accepted %s: %v", op, err)
		}
	}
}

func TestBrowserCannotAcquireAssistantCapability(t *testing.T) {
	c := &Client{}
	for _, data := range []string{`{"asBot":true}`, `{"AsBOT":true,"asBot":false}`, `{"veRsion":"other"}`} {
		if _, err := c.Call(t.Context(), "send", json.RawMessage(data)); err != invalid {
			t.Errorf("bad privilege check: %v", err)
		}
	}
	for _, op := range []string{"bot", "bot.busy"} {
		if _, err := c.Call(t.Context(), op, nil); err != invalid {
			t.Errorf("unexpected %s permission", op)
		}
	}
}
