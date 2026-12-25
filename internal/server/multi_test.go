package server

import (
	"encoding/json"
	"errors"
	"testing"
	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

type v2Call func(member, action string, data any, want error) any

func multiRoom(t *testing.T) v2Call {
	t.Helper()
	s, group := chatFixture(t)
	return func(member, action string, data any, want error) any {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.dispatch(t.Context(), &protocol.Request{RoomID: group, MemberID: member, Action: action, Data: raw})
		if !errors.Is(err, want) {
			t.Fatalf("%s %s: %v, want %v", member, action, err, want)
		}
		return got
	}
}

const aidA = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
const aidB = "bbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestTwoAssistantsOneMember(t *testing.T) {
	call := multiRoom(t)
	for id, name := range map[string]string{aidA: "采集助手", aidB: "测试助手"} {
		call("owner", "bot", map[string]any{"assistantId": id, "name": name, "version": "v", "allMembers": true}, nil)
	}
	list := call("owner", "poll", nil, nil).(map[string]any)["members"].([]member)
	if len(list) != 3 || list[1].UID == list[2].UID {
		t.Fatalf("wrong roster: %+v", list)
	}
	call("other", "join", map[string]string{"name": "乙"}, nil)
	q := call("other", "send", map[string]string{"requestId": "multi-question-001", "text": "@采集助手 @测试助手 请协作"}, nil).(message)
	answer := func(id, text string) map[string]any {
		return map[string]any{"asBot": true, "assistantId": id, "version": "v", "requestId": "wake-" + id + "-" + q.ID, "replyTo": q.ID, "text": text}
	}
	a := answer(aidA, "@测试助手 请验证")
	b := answer(aidB, "已检查")
	m1 := call("owner", "send", a, nil).(message)
	m2 := call("owner", "send", b, nil).(message)
	if m1.UID == m2.UID || m1.ID == m2.ID || m1.From != "采集助手" || m2.From != "测试助手" {
		t.Fatal(m1, m2)
	}
	if got := call("owner", "send", a, nil).(message); got.ID != m1.ID {
		t.Fatal("duplicate reply")
	}
	call("other", "send", a, store.ErrForbidden)
	a["assistantId"] = aidB
	call("owner", "send", a, store.ErrForbidden)
	b["requestId"] = "wake-" + aidB + "-" + m1.ID
	b["replyTo"] = m1.ID
	call("owner", "send", b, nil)
	a["assistantId"] = aidA
	a["requestId"] = "wake-" + aidA + "-" + m1.ID
	a["replyTo"] = m1.ID
	call("owner", "send", a, store.ErrForbidden)
	call("owner", "bot", map[string]string{"assistantId": aidA, "version": "v"}, nil)
	if len(call("owner", "poll", nil, nil).(map[string]any)["members"].([]member)) != 3 {
		t.Fatal("unbinding affected sibling")
	}
}

func TestLiveCardAndReorderedReply(t *testing.T) {
	call := multiRoom(t)
	cfg := map[string]any{"assistantId": aidA, "name": "甲助手", "version": "v", "allMembers": true}
	call("owner", "bot", cfg, nil)
	call("other", "join", map[string]string{"name": "乙"}, nil)
	q1 := call("other", "send", map[string]string{"requestId": "reorder-question-01", "text": "@甲助手 先问"}, nil).(message)
	q2 := call("owner", "send", map[string]string{"requestId": "reorder-question-02", "text": "@甲助手 再问"}, nil).(message)
	cfg["name"] = "丙助手"
	cfg["update"] = true
	call("owner", "bot", cfg, nil)
	reply := map[string]any{"asBot": true, "assistantId": aidA, "version": "v", "text": "答复", "replyTo": q2.ID, "requestId": protocol.ReplyID(aidA, q2.ID), "questionIds": []string{q2.ID, q1.ID}}
	cfg["allMembers"] = false
	cfg["allowed"] = []string{"owner"}
	call("owner", "bot", cfg, nil)
	call("owner", "send", reply, store.ErrForbidden)
	cfg["allowed"] = []string{"other", "owner"}
	call("owner", "bot", cfg, nil)
	reply["questionIds"] = []string{q2.ID, q2.ID}
	call("owner", "send", reply, store.ErrInvalid)
	reply["questionIds"] = []string{q2.ID, q1.ID}
	m := call("owner", "send", reply, nil).(message)
	if m.ReplyTo != q2.ID || m.From != "丙助手" {
		t.Fatal(m)
	}
}
