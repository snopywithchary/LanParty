package server

import (
	"encoding/json"
	"errors"
	"testing"
	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

func TestOperationReceiptScope(t *testing.T) {
	s, group := chatFixture(t)
	call := func(who, action string, d map[string]any, want error) any {
		t.Helper()
		data, _ := json.Marshal(d)
		v, err := s.dispatch(t.Context(), &protocol.Request{MemberID: who, RoomID: group, Action: action, Data: data})
		if !errors.Is(err, want) {
			t.Fatalf("%s %v", action, err)
		}
		return v
	}
	call("owner", "bot", map[string]any{"name": "助手", "version": "v", "allMembers": true}, nil)
	call("guest", "join", map[string]any{"name": "乙"}, nil)
	m := call("guest", "send", map[string]any{"text": "@助手 /执行 统计", "requestId": "request-operation-01"}, nil).(message)
	for _, state := range []string{"pending", "running", "approved"} {
		call("owner", "operation.status", map[string]any{"asBot": true, "version": "v", "id": m.ID, "text": state}, nil)
	}
	query := map[string]any{"id": m.ID}
	if got := call("guest", "operation.status", query, nil); got != "running" {
		t.Fatal(got)
	}
	call("owner", "operation.status", query, store.ErrForbidden)
	call("guest", "operation.status", map[string]any{"text": "approved", "id": m.ID}, store.ErrForbidden)
}
