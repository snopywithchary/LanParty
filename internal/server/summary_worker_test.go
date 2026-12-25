package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

func TestWorkerRestrictedToDesktopSubscription(t *testing.T) {
	s, id := chatFixture(t)
	req := &protocol.Request{RoomID: id, MemberID: "owner"}
	for _, action := range []string{"worker.heartbeat", "job.claim", "job.renew", "job.complete", "job.fail"} {
		req.Action = action
		for _, h := range []http.Header{{"Origin": {"http://127.0.0.1:7799"}}, {"Sec-Fetch-Site": {"same-origin"}}} {
			if _, err := s.httpCall(t.Context(), h, req); !errors.Is(err, store.ErrForbidden) {
				t.Fatalf("%s browser accepted: %v", action, err)
			}
		}
	}
	call := func(action, data string) (any, error) {
		return s.dispatch(t.Context(), &protocol.Request{RoomID: id, MemberID: "owner", Action: action, Data: json.RawMessage(data)})
	}
	const heartbeat = `{"device":"33333333-3333-4333-8333-333333333333","available":true}`
	if _, err := call("worker.heartbeat", heartbeat); !errors.Is(err, errOffline) {
		t.Fatal("registered without live desktop connection", err)
	}
	if _, err := call("send", `{"text":"第一条","requestId":"worker-request-001"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call("summary.request", "{}"); err != nil {
		t.Fatal(err)
	}
	claim := func() string {
		t.Helper()
		v, err := call("worker.heartbeat", heartbeat)
		o, ok := v.(map[string]string)
		if err != nil || !ok || o["lease"] == "" {
			t.Fatal("no offer", err)
		}
		key := fmt.Sprintf(`{"device":"33333333-3333-4333-8333-333333333333","id":%q,"lease":%q}`, o["offer"], o["lease"])
		if _, err = call("job.claim", key); err != nil {
			t.Fatal(err)
		}
		return key
	}
	_, closeFirst, err := s.attach(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	key := claim()
	sub, closeNext, err := s.attach(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer closeNext()
	if _, err = call("job.renew", key); !errors.Is(err, errLease) {
		t.Fatal("replaced worker retained lease", err)
	}
	next := claim()
	closeFirst()
	if _, err = call("job.renew", next); err != nil {
		t.Fatal("old close released new assignment", err)
	}
	r, err := s.room(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	for range cap(sub.events) {
		r.changed()
	}
	r.mu.Unlock()
	if _, err = call("job.renew", next); !errors.Is(err, errLease) {
		t.Fatal("detached worker retained lease", err)
	}
	if _, err = call("worker.heartbeat", heartbeat); !errors.Is(err, errOffline) {
		t.Fatal("late heartbeat reinstated worker", err)
	}
}
