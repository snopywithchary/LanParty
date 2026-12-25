package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

func chatFixture(t *testing.T) (*Server, string) {
	t.Helper()
	db, err := store.Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := newServer(db)
	result, err := s.dispatch(t.Context(), &protocol.Request{Action: "create", MemberID: "owner", Data: json.RawMessage(`{"name":"甲","title":"开发群"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return s, result.(map[string]string)["roomId"]
}

func TestSubscribeAndCommit(t *testing.T) {
	s, id := chatFixture(t)
	req := &protocol.Request{RoomID: id, MemberID: "owner", Action: "send", Data: json.RawMessage(`{"text":"一条消息","requestId":"same-0000000000001"}`)}
	// The send and subscription may win in either order. The message must
	// appear in the ready watermark or as the first push, never in both.
	done := make(chan error, 1)
	go func() { _, err := s.dispatch(t.Context(), req); done <- err }()
	sub, release, err := s.attach(t.Context(), &protocol.Request{MemberID: "owner", RoomID: id})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	ready := <-sub.events
	if ready.Type != "ready" || len(ready.Members) != 1 {
		t.Fatal(ready)
	}
	saved, err := s.dispatch(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if ready.Cursor == "0" {
		if len(sub.events) != 1 {
			t.Fatal("expected one event")
		}
		e := <-sub.events
		if e.Type != "message" || e.Message.ID != saved.(message).ID {
			t.Fatal(e)
		}
	} else if ready.Cursor != "1" {
		t.Fatal(ready)
	}
	if len(sub.events) > 0 {
		t.Fatal("duplicate push")
	}
	if _, err = s.dispatch(t.Context(), &protocol.Request{Action: "endRoom", MemberID: "owner", RoomID: id}); err != nil {
		t.Fatal(err)
	}
	if e := <-sub.events; e.Type != "ended" {
		t.Fatal(e)
	}
	if _, err = s.dispatch(t.Context(), req); !errors.Is(err, store.ErrEnded) {
		t.Fatal("closed room accepted a retry", err)
	}
}

func TestSubscriberReplacementAndBackpressure(t *testing.T) {
	s, id := chatFixture(t)
	req := &protocol.Request{RoomID: id, MemberID: "other"}
	if _, _, err := s.attach(t.Context(), req); !errors.Is(err, errOffline) {
		t.Fatal("unauthorized subscriber", err)
	}
	req.MemberID = "owner"
	old, release, err := s.attach(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	// A terminal notification must not wait for space in the push queue.
	for len(old.events) < cap(old.events) {
		old.events <- event{Type: "members"}
	}
	current, closeCurrent, err := s.attach(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer closeCurrent()
	release()
	select {
	case terminal, ok := <-old.stop:
		if !ok || terminal.Type != "replaced" {
			t.Fatal("old client would reconnect and take over again", terminal)
		}
	default:
		t.Fatal("old connection remained open")
	}
	s.expire(time.Now().Add(2 * time.Minute))
	r, err := s.room(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if p := r.people["owner"]; p == nil || p.stream != current {
		t.Fatal("active connection expired")
	}
	if ready := <-current.events; ready.Type != "ready" {
		t.Fatal(ready)
	}
	r.changed()
	if e := <-current.events; e.Type != "members" {
		t.Fatal("new connection stopped receiving events", e)
	}
	for range cap(current.events) + 1 {
		r.changed()
	}
	select {
	case terminal, ok := <-current.stop:
		if ok {
			t.Fatal("backpressure should allow reconnect", terminal)
		}
	default:
		t.Fatal("slow subscriber was not disconnected")
	}
	s.expire(time.Now().Add(2 * time.Minute))
	if len(r.people) != 0 {
		t.Fatal("disconnected member did not expire")
	}
}

func TestSubscriberReplacementKeepsNewLease(t *testing.T) {
	s, id := chatFixture(t)
	req := &protocol.Request{RoomID: id, MemberID: "owner"}
	_, releaseOld, err := s.attach(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	_, releaseNew, err := s.attach(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseNew()
	call := func(action, data string) any {
		t.Helper()
		v, err := s.dispatch(t.Context(), &protocol.Request{RoomID: id, MemberID: "owner", Action: action, Data: json.RawMessage(data)})
		if err != nil {
			t.Fatal(action, err)
		}
		return v
	}
	call("send", `{"text":"待摘要","requestId":"summary-0000000001"}`)
	call("summary.request", "{}")
	offer := call("worker.heartbeat", `{"device":"11111111-1111-1111-1111-111111111111","available":true}`).(map[string]string)
	key := fmt.Sprintf(`{"id":%q,"lease":%q,"device":"11111111-1111-1111-1111-111111111111"}`, offer["offer"], offer["lease"])
	call("job.claim", key)
	releaseOld()
	call("job.renew", key)
}

func TestMemberLimitAndNameReuse(t *testing.T) {
	s, id := chatFixture(t)
	join := func(uid, name string) error {
		b, _ := json.Marshal(map[string]string{"name": name})
		_, err := s.dispatch(t.Context(), &protocol.Request{Action: "join", RoomID: id, MemberID: uid, Data: b})
		return err
	}
	if err := join("guest", "甲"); !errors.Is(err, errTaken) {
		t.Fatal(err)
	}
	for i := 1; i < 48; i++ {
		if err := join(fmt.Sprint(i), fmt.Sprintf("成员%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := join("extra", "乙"); !errors.Is(err, errFull) {
		t.Fatal(err)
	}
	if _, err := s.dispatch(t.Context(), &protocol.Request{Action: "leave", RoomID: id, MemberID: "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := join("extra", "甲"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dispatch(t.Context(), &protocol.Request{Action: "endRoom", RoomID: id, MemberID: "extra"}); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("nickname transferred ownership", err)
	}
}
