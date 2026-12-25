package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"tongpin.local/lan/internal/server/store"
)

func TestDiscussionControlsAndContinuity(t *testing.T) {
	call := multiRoom(t)
	call("guest", "join", map[string]string{"name": "乙"}, nil)
	call("visitor", "join", map[string]string{"name": "丙"}, nil)
	for id, name := range map[string]string{aidA: "采集助手", aidB: "测试助手"} {
		call("owner", "bot", map[string]any{"assistantId": id, "name": name, "version": "v", "allMembers": true}, nil)
	}
	root := call("guest", "send", map[string]string{"requestId": "initial-question-123", "text": "@采集助手 请讨论"}, nil).(message)
	ctl := map[string]string{"id": root.ID, "state": "paused"}
	call("visitor", "discussion.set", ctl, store.ErrForbidden)
	call("guest", "discussion.set", ctl, nil)
	ctl["state"] = "active"
	call("owner", "discussion.set", ctl, nil)
	last := root
	for i := 0; i < 34; i++ {
		id := []string{aidA, aidB}[i%2]
		target := []string{"测试助手", "采集助手"}[i%2]
		last = call("owner", "send", map[string]any{"asBot": true, "assistantId": id, "version": "v", "requestId": "wake-" + id + "-" + last.ID, "replyTo": last.ID, "text": fmt.Sprintf("@%s 第%d次核对", target, i+1)}, nil).(message)
	}
	read := func(id string) (string, []message) {
		raw, _ := json.Marshal(call("guest", "discussion.get", map[string]string{"id": id}, nil))
		var result struct {
			State    string
			Messages []message
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result.State, result.Messages
	}
	if state, msgs := read(last.ID); state != "active" || len(msgs) != 35 || msgs[0].ID != root.ID || msgs[34].ID != last.ID {
		t.Fatal(state, len(msgs))
	}
	ctl["state"] = "ended"
	call("guest", "discussion.set", ctl, nil)
	ctl["state"] = "active"
	call("owner", "discussion.set", ctl, store.ErrConflict)
	if state, _ := read(root.ID); state != "ended" {
		t.Fatal(state)
	}
}

// Two public chains use the same participants. Only the chosen chain may be
// paused by a repeated invitation, and context is cut at the question.
func TestInterleavedDiscussionsAndRepeatPause(t *testing.T) {
	call := multiRoom(t)
	call("guest", "join", map[string]string{"name": "乙"}, nil)
	call("visitor", "join", map[string]string{"name": "丙"}, nil)
	for _, bot := range []struct{ member, id, name string }{{"owner", aidA, "采集助手"}, {"guest", aidB, "测试助手"}} {
		call(bot.member, "bot", map[string]any{"assistantId": bot.id, "name": bot.name, "version": "v", "allMembers": true}, nil)
	}
	first := call("visitor", "send", map[string]string{"requestId": "question-one-123", "text": "@采集助手 第一条"}, nil).(message)
	other := call("guest", "send", map[string]string{"requestId": "question-two-123", "text": "@采集助手 第二条"}, nil).(message)
	answer := func(m message, id, text string) message {
		user := "owner"
		if id == aidB {
			user = "guest"
		}
		return call(user, "send", map[string]any{"asBot": true, "version": "v", "assistantId": id, "requestId": "wake-" + id + "-" + m.ID, "replyTo": m.ID, "text": text}, nil).(message)
	}
	state := func(m message) string {
		return call("guest", "discussion.state", map[string]string{"id": m.ID}, nil).(store.Discussion).State
	}
	a := answer(first, aidA, "@测试助手 请复核")
	b := answer(a, aidB, "@采集助手 收到")
	last := answer(other, aidA, "@测试助手 请复核")
	repeated := answer(b, aidA, "@测试助手   请复核")
	if state(first) != "paused" || repeated.DiscussionState != "paused" || state(last) != "active" {
		t.Fatal("repeat guard leaked across discussions")
	}
	call("visitor", "discussion.set", map[string]string{"id": first.ID, "state": "active"}, nil)
	continued := answer(repeated, aidB, "@采集助手 收到")
	if state(continued) != "active" {
		t.Fatal("explicit resume did not clear the previous repetition")
	}
	for i := 0; i < 38; i++ {
		last = answer(last, []string{aidB, aidA}[i%2], fmt.Sprintf("@%s 二号进度%d", []string{"采集助手", "测试助手"}[i%2], i))
	}
	still := answer(continued, aidA, "@测试助手 再核对一次")
	_ = answer(still, aidB, "@采集助手 未来消息")
	raw, _ := json.Marshal(call("guest", "context.get", map[string]any{"id": still.ID, "asBot": true, "version": "v", "assistantId": aidB}, nil))
	var result struct {
		Messages  []message
		Reference struct{ Discussion []struct{ ID, Text string } }
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	chain := result.Reference.Discussion
	if len(result.Messages) != 30 || len(chain) != 5 || chain[0].ID != first.ID || chain[4].ID != continued.ID {
		t.Fatal("wrong context before question", len(result.Messages), chain)
	}
	call("owner", "discussion.set", map[string]string{"id": first.ID, "state": "ended"}, nil)
	if state(last) != "active" || state(still) != "ended" {
		t.Fatal("ending one conversation affected another")
	}
}
