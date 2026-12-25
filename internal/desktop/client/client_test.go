package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"testing"
	"testing/fstest"
	"time"

	"tongpin.local/lan/internal/server"
	"tongpin.local/lan/internal/server/store"
)

func fixture(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func serve(t *testing.T, db *store.Store, address string) (string, func()) {
	t.Helper()
	if address == "" {
		address = "127.0.0.1:0"
	}
	l, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	assets := fstest.MapFS{}
	for _, name := range []string{"index.html", "diagram.html", "client.js", "diagram.js", "mark.svg", "style.css"} {
		assets[name] = &fstest.MapFile{}
	}
	s, err := server.New(db, l.Addr().String(), assets)
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.Serve(ctx, l); err != nil {
			t.Error(err)
		}
	}()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return "http://" + l.Addr().String(), stop
}

type patch struct {
	Online          *bool
	Cursor, Problem string
	Messages        []struct{ Cursor, ID, Text string }
}

type subscriber struct {
	patches chan patch
	done    chan error
}

func follow(t *testing.T, c *Client, since string) subscriber {
	t.Helper()
	s := subscriber{make(chan patch, 30), make(chan error, 1)}
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	go func() {
		s.done <- c.Follow(ctx, since, func(raw json.RawMessage) {
			var p patch
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Error(err)
			}
			select {
			case s.patches <- p:
			case <-ctx.Done():
			}
		})
	}()
	return s
}

func (s subscriber) next(t *testing.T) patch {
	t.Helper()
	select {
	case p := <-s.patches:
		return p
	case <-time.After(12 * time.Second):
		t.Fatal("no subscription update")
	}
	return patch{}
}

func (s subscriber) online(t *testing.T, cursor string) {
	t.Helper()
	p := s.next(t)
	if p.Online == nil || !*p.Online || p.Cursor != cursor {
		t.Fatal("not online", p)
	}
}

func (s subscriber) finish(t *testing.T, code string) {
	t.Helper()
	select {
	case err := <-s.done:
		if code == "" {
			if err != nil {
				t.Fatal(err)
			}
		} else {
			if !IsTerminal(err) {
				t.Fatal("non-terminal error", err)
			}
			checkCode(t, err, code)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("subscription did not stop")
	}
}

func checkCode(t *testing.T, err error, code string) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != code {
		t.Fatalf("wanted %s, got %v", code, err)
	}
}

func call(t *testing.T, c *Client, action string, data any) json.RawMessage {
	t.Helper()
	var body json.RawMessage
	if data != nil {
		body = encode(data)
	}
	raw, err := c.Call(t.Context(), action, body)
	if err != nil {
		t.Fatal(action, err)
	}
	return raw
}

func TestGroupRPCAndReplacement(t *testing.T) {
	db := fixture(t)
	origin, _ := serve(t, db, "")
	ctx := t.Context()
	if id, err := Probe(ctx, origin); err != nil || id != db.ServerID() {
		t.Fatal(id, err)
	}
	owner, initial, err := Create(ctx, origin, "甲", "讨论组")
	if err != nil {
		t.Fatal(err)
	}
	id := owner.Identity()
	if bytes.Contains(initial, []byte(id.Secret)) || id.ServerID != db.ServerID() {
		t.Fatal("invalid public snapshot")
	}
	guest, snapshot, err := Join(ctx, origin, id.RoomID, "乙", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(snapshot, []byte("讨论组")) || bytes.Contains(snapshot, []byte(guest.Identity().Secret)) {
		t.Fatal("bad join snapshot")
	}
	a := follow(t, owner, "")
	a.online(t, "0")
	raw := bytes.Repeat([]byte("x"), 256<<10)
	var upload struct{ ID string }
	if json.Unmarshal(call(t, owner, "fileStart", map[string]any{"name": "资料.txt", "size": len(raw)}), &upload) != nil || upload.ID == "" {
		t.Fatal("upload ID")
	}
	part := map[string]any{"id": upload.ID, "index": 0, "data": rawURL.EncodeToString(raw)}
	call(t, owner, "filePut", part)
	data := map[string]any{"requestId": "request-0000000001", "text": "测试消息", "files": []string{upload.ID}}
	first := call(t, owner, "send", data)
	if !bytes.Equal(first, call(t, owner, "send", data)) || !bytes.Equal(first, call(t, owner, "receipt", data)) {
		t.Fatal("lost receipt")
	}
	data["text"] = "冲突消息"
	_, err = owner.Call(ctx, "send", encode(data))
	checkCode(t, err, "conflict")
	p := a.next(t)
	if p.Cursor != "1" || len(p.Messages) != 1 || p.Messages[0].Text != "测试消息" {
		t.Fatal("lost push", p)
	}
	var got struct{ Data string }
	if json.Unmarshal(call(t, guest, "fileGet", map[string]any{"id": upload.ID, "index": 0}), &got) != nil || got.Data != part["data"] {
		t.Fatal("download mismatch")
	}
	call(t, guest, "poll", nil)
	call(t, guest, "history.progress", nil)
	call(t, guest, "history.search", map[string]string{"q": "测试消息"})
	var counts struct {
		Total   int
		Senders []struct{ Name, UID string }
	}
	facets := call(t, guest, "history.facets", map[string]string{"kind": "file", "q": "测试消息"})
	var published struct{ UID string }
	if json.Unmarshal(first, &published) != nil || published.UID == "" || json.Unmarshal(facets, &counts) != nil ||
		counts.Total != 1 || len(counts.Senders) != 1 || counts.Senders[0].Name != "甲" || counts.Senders[0].UID != published.UID {
		t.Fatal("history facets do not match the published message")
	}
	call(t, guest, "context.get", map[string]string{"id": p.Messages[0].ID})
	call(t, guest, "knowledge.search", nil)
	call(t, owner, "summary.request", nil)
	call(t, guest, "summary.get", nil)
	_, err = guest.Call(ctx, "endRoom", nil)
	checkCode(t, err, "forbidden")
	next, _, err := Join(ctx, origin, id.RoomID, id.Name, &id)
	if err != nil {
		t.Fatal(err)
	}
	b := follow(t, next, "")
	b.online(t, "1")
	a.finish(t, "replaced")
	_, err = owner.Call(ctx, "leave", nil)
	checkCode(t, err, "offline")
	call(t, guest, "leave", nil)
	_, err = guest.Call(ctx, "poll", nil)
	checkCode(t, err, "offline")
	call(t, next, "endRoom", nil)
	_, _, err = Join(ctx, origin, id.RoomID, id.Name, &id)
	checkCode(t, err, "ended")
}

func TestReplayAndRestart(t *testing.T) {
	db := fixture(t)
	ctx := t.Context()
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	uid, err := MemberID(secret)
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.CreateGroup(ctx, "历史", uid, "甲")
	if err != nil {
		t.Fatal(err)
	}
	publish := func(n int) {
		t.Helper()
		_, err := db.Send(ctx, store.Input{Sender: store.Sender{GroupID: g.ID, MemberID: uid, Role: "human"}, From: "甲", RequestID: fmt.Sprintf("request-%012d", n), Text: "未读"})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 103; i++ {
		publish(i)
	}
	origin, stop := serve(t, db, "")
	id := Identity{Origin: origin, ServerID: db.ServerID(), RoomID: g.ID, Name: "甲", Secret: secret}
	c, _, err := Join(ctx, origin, g.ID, id.Name, &id)
	if err != nil {
		t.Fatal(err)
	}
	s := follow(t, c, "1")
	first, second := s.next(t), s.next(t)
	if len(first.Messages) != 100 || first.Messages[0].Cursor != "2" || first.Cursor != "101" || len(second.Messages) != 2 || second.Cursor != "103" {
		t.Fatal("replay did not use the saved contiguous cursor")
	}
	s.online(t, "103")
	stop()
	if p := s.next(t); p.Online == nil || *p.Online {
		t.Fatal("expected disconnect", p)
	}
	publish(104)
	serve(t, db, origin[len("http://"):])
	if p := s.next(t); p.Cursor != "104" || len(p.Messages) != 1 {
		t.Fatal("lost message after server restart", p)
	}
	s.online(t, "104")
	if !bytes.Contains(call(t, c, "poll", nil), []byte("104")) {
		t.Fatal("cannot call after reconnect")
	}
	id.ServerID = "another-server"
	_, _, err = Join(ctx, origin, g.ID, id.Name, &id)
	checkCode(t, err, "forbidden")
	call(t, c, "leave", nil)
	s.finish(t, "")
}
