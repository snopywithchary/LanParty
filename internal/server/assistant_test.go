package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

func TestBrowserAssistantBoundary(t *testing.T) {
	s, group := chatFixture(t)
	ctx := t.Context()
	req := &protocol.Request{RoomID: group, MemberID: "owner", Action: "bot", Data: json.RawMessage(`{"name":"助手","version":"v","allMembers":true}`)}
	for _, header := range []http.Header{{"Origin": {"http://127.0.0.1:7799"}}, {"Sec-Fetch-Site": {"same-origin"}}} {
		if _, err := s.httpCall(ctx, header, req); !errors.Is(err, store.ErrForbidden) {
			t.Fatal("web bot registration", err)
		}
	}
	if _, err := s.httpCall(ctx, nil, req); err != nil {
		t.Fatal(err)
	}
	header := http.Header{"Origin": {"http://127.0.0.1:7799"}}
	req.Data = json.RawMessage(`{"asBot":true,"version":"v","id":"x"}`)
	for _, action := range []string{"bot.progress", "bot.busy", "send", "receipt", "fileStart", "filePut", "fileDrop", "fileGet", "context.get"} {
		req.Action = action
		if _, err := s.httpCall(ctx, header, req); !errors.Is(err, store.ErrForbidden) {
			t.Fatalf("%s: %v", action, err)
		}
	}
	req.Action = "send"
	req.Data = json.RawMessage(`{"role":"human","uid":"outsider-bot","from":"伪造者","by":"伪造者","text":"测试","requestId":"manual-browser-001"}`)
	result, err := s.httpCall(ctx, header, req)
	if err != nil {
		t.Fatal(err)
	}
	m := result.(message)
	if m.Role != "human" || m.UID != "owner" || m.From != "甲" || m.By != "" {
		t.Fatal("accepted supplied identity")
	}
}

func TestBotPresenceAndAuthorization(t *testing.T) {
	if code, message := failure(errBinding); code != "conflict" || message == "" {
		t.Fatal("missing assistant binding conflict")
	}
	s, group := chatFixture(t)
	ctx := t.Context()
	call := func(uid, action string, d any, want error) any {
		t.Helper()
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.dispatch(ctx, &protocol.Request{MemberID: uid, RoomID: group, Action: action, Data: data})
		if !errors.Is(err, want) {
			t.Fatalf("%s %s: %v want %v", uid, action, err, want)
		}
		return got
	}
	sub, release, err := s.attach(ctx, &protocol.Request{MemberID: "owner", RoomID: group})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	<-sub.events
	call("owner", "bot", map[string]any{"name": "甲", "version": "v", "allMembers": true}, errTaken)
	call("owner", "bot", map[string]any{"name": "助手", "version": "v", "project": "一\n二", "allMembers": true}, store.ErrInvalid)
	bind := map[string]any{"name": "甲助手", "project": "采集", "responsibility": "时钟", "version": "private-version", "allowed": []string{"guest"}}
	call("owner", "bot", bind, nil)
	roster := (<-sub.events).Members
	if len(roster) != 2 || roster[1].UID != "owner-bot" || roster[1].By != "甲" || roster[1].Project != "采集" {
		t.Fatalf("bad roster: %+v", roster)
	}
	call("owner", "bot.busy", map[string]any{"version": "private-version", "busy": true}, nil)
	if !(<-sub.events).Members[1].Busy {
		t.Fatal("missing busy state")
	}
	call("owner", "bot", bind, nil)
	for field, value := range map[string]any{"name": "别名", "project": "更新", "responsibility": "变更", "allowed": []string{"other"}, "allMembers": true} {
		old, exists := bind[field]
		bind[field] = value
		call("owner", "bot", bind, store.ErrConflict)
		if exists {
			bind[field] = old
		} else {
			delete(bind, field)
		}
	}
	if len(sub.events) != 0 || !call("owner", "poll", nil, nil).(map[string]any)["members"].([]member)[1].Busy {
		t.Fatal("same version replay changed roster or busy state")
	}
	call("other", "join", map[string]string{"name": "甲助手"}, errTaken)
	call("other", "join", map[string]string{"name": "乙"}, nil)
	call("guest", "join", map[string]string{"name": "丙"}, nil)
	bad := call("other", "send", map[string]string{"text": "@甲助手 无授权", "requestId": "shared-question-001"}, nil).(message)
	good := call("guest", "send", map[string]string{"text": "@甲助手 已授权", "requestId": "shared-question-001"}, nil).(message)
	room, _ := s.room(ctx, group)
	if list := room.progressSnapshot(); len(list) != 1 || list[0].ID != good.ID || list[0].State != "waiting" {
		t.Fatalf("waiting: %+v", list)
	}
	progress := map[string]any{"version": "private-version", "id": good.ID, "sequence": 2, "state": "read"}
	call("other", "bot.progress", progress, store.ErrForbidden)
	call("owner", "bot.progress", progress, nil)
	progress["sequence"] = 1
	progress["state"] = "queued"
	call("owner", "bot.progress", progress, nil)
	if list := room.progressSnapshot(); len(list) != 1 || list[0].State != "read" {
		t.Fatalf("late progress: %+v", list)
	}
	progress["id"] = bad.ID
	call("owner", "bot.progress", progress, store.ErrForbidden)
	progress["id"] = good.ID
	progress["state"] = "sensitive"
	call("owner", "bot.progress", progress, store.ErrInvalid)
	call("guest", "leave", nil, nil)
	reply := map[string]any{"asBot": true, "version": "private-version", "text": "回复", "replyTo": good.ID, "requestId": "wake-" + good.ID}
	call("other", "send", reply, store.ErrForbidden)
	reply["questionIds"] = []string{good.ID, bad.ID}
	call("owner", "send", reply, store.ErrForbidden)
	delete(reply, "questionIds")
	reply["requestId"] = "arbitrary-request"
	call("owner", "send", reply, store.ErrForbidden)
	reply["requestId"] = "wake-" + good.ID
	call("owner", "send", reply, nil)
	progress["state"] = "read"
	progress["sequence"] = 3
	call("owner", "bot.progress", progress, nil)
	if len(room.progressSnapshot()) != 0 {
		t.Fatal("late activity revived a completed task")
	}
	// An older socket closing after replacement must not remove a newly
	// registered assistant. Closing the current stream must remove it.
	_, releaseNew, err := s.attach(ctx, &protocol.Request{MemberID: "owner", RoomID: group})
	if err != nil {
		t.Fatal(err)
	}
	defer releaseNew()
	call("owner", "send", reply, store.ErrForbidden)
	call("owner", "bot", bind, nil)
	release()
	call("owner", "send", reply, nil)
	releaseNew()
	call("owner", "send", reply, store.ErrForbidden)
}

func TestBotHandoffRequiresOriginalIdentity(t *testing.T) {
	s, group := chatFixture(t)
	ctx := t.Context()
	call := func(uid, action string, d any) (any, error) {
		raw, _ := json.Marshal(d)
		return s.dispatch(ctx, &protocol.Request{MemberID: uid, RoomID: group, Action: action, Data: raw})
	}
	must := func(uid, action string, d any) any {
		t.Helper()
		result, err := call(uid, action, d)
		if err != nil {
			t.Fatal(action, err)
		}
		return result
	}
	must("other", "join", map[string]string{"name": "乙"})
	must("owner", "bot", map[string]any{"name": "甲助手", "version": "va", "allMembers": true})
	target := map[string]any{"name": "乙助手", "version": "vb", "allMembers": true}
	must("other", "bot", target)
	q := must("owner", "send", map[string]string{"text": "@甲助手 请和乙讨论", "requestId": "question-request01"}).(message)
	target["version"] = "vc"
	must("other", "bot", target)
	reply := map[string]any{"asBot": true, "version": "va", "requestId": "wake-" + q.ID, "replyTo": q.ID, "text": "@乙助手 来讨论", "targets": []any{map[string]string{"uid": "other-bot", "name": "乙助手"}}}
	if _, err := call("owner", "send", reply); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("handoff to rebound assistant", err)
	}
	delete(reply, "targets")
	if _, err := call("owner", "send", reply); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("unchecked handoff", err)
	}
	target["version"], target["name"] = "vb", "改名助手"
	must("other", "bot", target)
	reply["text"] = "@改名助手 来讨论"
	if _, err := call("owner", "send", reply); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("handoff after version reuse and rename", err)
	}
	reply["text"] = "@甲助手 对方已改绑，请重新点名。"
	saved := must("owner", "send", reply).(message)
	reply["replyTo"], reply["requestId"] = saved.ID, "wake-"+saved.ID
	if _, err := call("owner", "send", reply); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("bot answered its own tag", err)
	}
	for _, text := range []string{"foo@甲助手", "@@甲助手", "@甲助手2", "@甲助手-more", "@甲助手.test"} {
		if mentioned(text, "甲助手") {
			t.Fatal("false wake", text)
		}
	}
	if !mentioned("你好，@甲助手 请回复", "甲助手") {
		t.Fatal("missed wake")
	}
	s.expire(time.Now().Add(2 * time.Minute))
	if _, err := call("owner", "send", reply); !errors.Is(err, errOffline) {
		t.Fatal("offline user could reply", err)
	}
}
