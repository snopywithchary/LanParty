package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

func TestBoundProactivePost(t *testing.T) {
	s, group := chatFixture(t)
	call := func(uid, action string, value map[string]any, want error, headers ...http.Header) any {
		t.Helper()
		raw, _ := json.Marshal(value)
		var header http.Header
		if len(headers) > 0 {
			header = headers[0]
		}
		result, err := s.httpCall(t.Context(), header, &protocol.Request{RoomID: group, MemberID: uid, Action: action, Data: raw})
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", action, err, want)
		}
		return result
	}
	bind := map[string]any{"name": "甲助手", "version": "v1", "allMembers": true}
	call("owner", "bot", bind, nil)
	call("second", "join", map[string]any{"name": "乙"}, nil)
	other := map[string]any{"name": "乙助手", "version": "v2", "allMembers": true}
	call("second", "bot", other, nil)
	post := map[string]any{"asBot": true, "proactive": true, "version": "v1", "requestId": "share-abcdefghijklmnopqrstuvwx", "text": "@乙助手 请核对", "targets": []map[string]string{{"uid": "second-bot", "name": "乙助手"}}}
	call("owner", "send", post, store.ErrForbidden, http.Header{"Origin": {"http://127.0.0.1:7799"}})
	call("owner", "bot.busy", map[string]any{"version": "v1", "busy": true}, nil)
	call("owner", "send", post, store.ErrForbidden)
	call("owner", "bot.busy", map[string]any{"version": "v1", "busy": false}, nil)
	got := call("owner", "send", post, nil).(message)
	if got.UID != "owner-bot" || got.Role != "bot" || got.From != "甲助手" || got.ReplyTo != "" || got.By != "甲" || got.ID == "" {
		t.Fatal("unexpected public sender")
	}
	if call("owner", "send", post, nil).(message).ID != got.ID {
		t.Fatal("duplicate")
	}
	post["text"] = "different @乙助手"
	call("owner", "send", post, store.ErrConflict)
	post["requestId"] = "wake-abcdefghijklmnopqrstuvwx"
	call("owner", "send", post, store.ErrForbidden)
	post["requestId"] = "share-abcdefghijklmnopqrstuvwz"
	post["replyTo"] = got.ID
	call("owner", "send", post, store.ErrForbidden)
	delete(post, "replyTo")
	post["version"] = "old"
	call("owner", "send", post, store.ErrForbidden)
	post["version"] = "v1"
	call("second", "leave", nil, nil)
	call("third", "join", map[string]any{"name": "丙"}, nil)
	call("third", "bot", other, nil)
	call("owner", "send", post, store.ErrForbidden)
	delete(post, "targets")
	call("owner", "send", post, store.ErrForbidden)
	post["text"] = "独立分享"
	call("owner", "send", post, nil)
}
