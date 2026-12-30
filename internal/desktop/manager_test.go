package desktop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/wake"
)

// Use real manager state transitions and hooks with synthetic pages instead
// of opening a network connection or persisting synthetic device identities.
func twoRooms(t *testing.T, hooks Hooks) (*Manager, *session, *session) {
	t.Helper()
	m := New(t.TempDir(), hooks)
	m.Start()
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.volatile = true
	m.saved = profile.State{Device: "device-private", Current: "a", Accounts: []profile.Account{
		{Key: "a", RoomID: "1000000001", Title: "甲群", Name: "小林", MemberID: "mine-a", Secret: "private-key-a"},
		{Key: "b", RoomID: "1000000002", Title: "乙群", Name: "小林", MemberID: "mine-b", Secret: "private-key-b"},
	}}
	a, b := m.attach("a"), m.attach("b")
	a.online, b.online = true, true
	return m, a, b
}

func chat(seq int, uid, text string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("id-%d", seq), "ts": seq, "cursor": fmt.Sprint(seq), "uid": uid, "text": text, "from": "小王"})
	return raw
}

func command(t *testing.T, m *Manager, op, key, args string) Result {
	t.Helper()
	result := m.Bridge().Execute(op, key, args)
	if result.Code != "" {
		t.Fatalf("%s: %s", op, result.Message)
	}
	return result
}

func TestManagerNotificationPolicy(t *testing.T) {
	type notice struct {
		key, title string
		n          int
		at         bool
		preview    string
	}
	var notices []notice
	m, a, b := twoRooms(t, Hooks{Notify: func(key, title string, n int, at bool, preview string) {
		notices = append(notices, notice{key, title, n, at, preview})
	}})
	m.Focus(true)
	m.apply("a", a, page{Messages: []json.RawMessage{chat(1, "other", "@小林 你好")}})
	m.apply("b", b, page{Messages: []json.RawMessage{chat(1, "mine-b", "我发的")}})
	if len(notices) != 0 || m.account("a").Unread != 0 || m.account("b").Unread != 0 {
		t.Fatal("foreground or own message generated an alert")
	}
	// Disconnect, then catch up. Record unread and mentions without issuing a notification.
	m.problem("b", b, "重连中")
	online := true
	m.apply("b", b, page{Online: &online, Messages: []json.RawMessage{chat(2, "other", "离线期间 @小林")}})
	if len(notices) != 0 || m.account("b").Unread != 1 || !m.account("b").Mention {
		t.Fatal("replay must only update unread state")
	}
	m.apply("b", b, page{Messages: []json.RawMessage{chat(3, "other", "私密正文")}})
	if len(notices) != 1 || notices[0] != (notice{"b", "乙群", 2, true, ""}) {
		t.Fatalf("bad private notification: %+v", notices)
	}
	command(t, m, "mute", "b", "{}")
	m.apply("b", b, page{Messages: []json.RawMessage{chat(4, "other", "@小林 已静音")}})
	command(t, m, "mute", "b", "{}")
	command(t, m, "silent", "", "{}")
	m.apply("b", b, page{Messages: []json.RawMessage{chat(5, "other", "已全局静音")}})
	if len(notices) != 1 || m.account("b").Unread != 4 {
		t.Fatal("muting should preserve unread and suppress alerts")
	}
	command(t, m, "settings", "", `{"enabled":true,"preview":true}`)
	m.apply("b", b, page{Messages: []json.RawMessage{chat(6, "other", "新消息\n分行")}})
	if len(notices) != 2 || notices[1] != (notice{"b", "乙群", 5, true, "小王：新消息 分行"}) {
		t.Fatalf("bad notification: %+v", notices)
	}
	m.Activate("b")
	if m.account("b").Unread != 0 || m.account("b").Mention {
		t.Fatal("focused room was not marked read")
	}
}

func TestSelectionCancelsQueuedAlerts(t *testing.T) {
	m, _, b := twoRooms(t, Hooks{})
	m.Focus(false)
	m.apply("b", b, page{Messages: []json.RawMessage{chat(1, "other", "@小林 有空吗")}})
	if enabled, preview := m.NotificationPolicy("b"); !enabled || preview {
		t.Fatal("notification should hide its preview by default")
	}
	command(t, m, "settings", "", `{"enabled":true,"preview":true}`)
	if enabled, preview := m.NotificationPolicy("b"); !enabled || !preview {
		t.Fatal("preview policy not updated")
	}
	command(t, m, "mute", "b", "{}")
	if enabled, _ := m.NotificationPolicy("b"); enabled {
		t.Fatal("queued notification survived mute")
	}
	command(t, m, "mute", "b", "{}")
	command(t, m, "select", "b", "{}")
	if enabled, _ := m.NotificationPolicy("b"); enabled || m.account("b").Mention || m.account("b").Unread > 0 {
		t.Fatal("explicitly opening the room did not acknowledge the message")
	}
}

func TestManagerTraySelectionAndBadge(t *testing.T) {
	badges := make(chan int, 32)
	m, a, b := twoRooms(t, Hooks{Badge: func(n int) { badges <- n }})
	wait := func(want int) {
		t.Helper()
		timeout := time.After(4 * time.Second)
		for {
			select {
			case n := <-badges:
				if n == want {
					return
				}
			case <-timeout:
				t.Fatalf("missing badge %d", want)
			}
		}
	}
	wait(0)
	m.Focus(false)
	m.apply("a", a, page{Messages: []json.RawMessage{chat(1, "other", "@小林 消息")}})
	wait(1)
	m.apply("b", b, page{Messages: []json.RawMessage{chat(1, "other", "群消息")}})
	wait(2)
	command(t, m, "mute", "b", "{}")
	wait(1)
	command(t, m, "mute", "b", "{}")
	wait(2)
	m.Activate("b")
	if m.account("b").Unread != 1 {
		t.Fatal("tray activation before window focus consumed unread")
	}
	m.Focus(true)
	wait(1)
	if m.account("b").Unread != 0 || !m.account("a").Mention {
		t.Fatal("focus changed another room")
	}
	command(t, m, "home", "", "{}")
	m.apply("b", b, page{Messages: []json.RawMessage{chat(2, "other", "新建群聊页面")}})
	wait(2)
	m.Focus(false)
	m.Focus(true)
	if m.account("b").Unread != 1 {
		t.Fatal("home view consumed unread")
	}
	command(t, m, "select", "a", "{}")
	wait(1)
	command(t, m, "leave", "b", "{}")
	wait(0)
	m.Activate("b")
	if m.saved.Current != "a" || m.account("a").Unread != 0 || !m.account("b").Left {
		t.Fatal("stale activation reopened a departed room")
	}
}

func TestManagerLateEventsAndShutdown(t *testing.T) {
	quit := make(chan struct{}, 1)
	m, _, old := twoRooms(t, Hooks{Quit: func() { quit <- struct{}{} }})
	m.Start() // repeat startup must not replace live sessions
	command(t, m, "leave", "b", "{}")
	if old.ctx.Err() == nil {
		t.Fatal("old connection was not canceled")
	}
	m.mu.Lock()
	m.account("b").Left = false
	current := m.attach("b")
	current.online = true
	m.mu.Unlock()
	m.problem("b", old, "迟到的断线")
	m.apply("b", old, page{Messages: []json.RawMessage{chat(1, "other", "已失效")}})
	if !current.online || len(current.messages) != 0 || m.account("b").Cursor != 0 {
		t.Fatal("stale connection changed new session")
	}
	m.apply("b", current, page{Messages: []json.RawMessage{chat(1, "other", "正常消息")}})
	m.apply("b", current, page{Messages: []json.RawMessage{json.RawMessage(`{"cursor":"1","ts":100,"text":"重复"}`), json.RawMessage(`{"cursor":"invalid","ts":101,"text":"错误游标"}`)}})
	if len(current.messages) != 1 || current.preview != "小王：正常消息" || current.ts != 1 || m.account("b").Unread != 1 {
		t.Error("duplicate/invalid cursor changed the snapshot")
	}
	command(t, m, "quit", "", "{}")
	select {
	case <-quit:
	case <-time.After(4 * time.Second):
		t.Fatal("quit hook not invoked")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if current.ctx.Err() == nil {
		t.Fatal("connection survived exit")
	}
	m.apply("b", current, page{Messages: []json.RawMessage{chat(2, "other", "退出后消息")}})
	m.Activate("b")
	m.Start()
	if m.saved.Current != "a" || m.account("b").Cursor != 1 || m.Bridge().Execute("state", "", "{}").Code != "closed" {
		t.Fatal("manager accepted work after exit")
	}
}

func TestManagerSnapshotAndDraft(t *testing.T) {
	m, a, _ := twoRooms(t, Hooks{})
	command(t, m, "draft", "a", `{"text":"草稿甲"}`)
	command(t, m, "draft", "b", `{"text":"草稿乙"}`)
	a.members = []member{{Name: "小林"}, {Name: "乙"}, {Name: "丙"}, {Name: "丁"}, {Name: "戊"}}
	m.apply("a", a, page{Messages: []json.RawMessage{chat(1, "other", "第一条")}})
	result := command(t, m, "state", "", "{}")
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"private-key-a", "private-key-b", "device-private", `"secret"`} {
		if bytes.Contains(bytes.ToLower(raw), []byte(key)) {
			t.Fatalf("snapshot contains %s", key)
		}
	}
	state := result.Value.(map[string]any)
	active := state["active"].(map[string]any)
	if active["draft"] != "草稿甲" || len(active["faces"].([]string)) != 4 {
		t.Fatal("wrong active draft or sidebar roster")
	}
	items := active["messages"].([]json.RawMessage)
	batch := page{}
	for i := 2; i <= 102; i++ {
		batch.Messages = append(batch.Messages, chat(i, "other", "更新"))
	}
	m.apply("a", a, batch)
	if len(a.messages) != 100 || len(items) != 1 || !bytes.Contains(items[0], []byte("第一条")) {
		t.Fatal("tail eviction mutated a prior snapshot")
	}
	switched := command(t, m, "select", "b", "{}").Value.(map[string]any)["active"].(map[string]any)
	if switched["draft"] != "草稿乙" {
		t.Fatal("wrong draft on switch")
	}
	oversized, _ := json.Marshal(map[string]string{"text": strings.Repeat("文", 4001)})
	if m.Bridge().Execute("draft", "b", string(oversized)).Code != "" || m.account("b").Draft != strings.Repeat("文", 4001) {
		t.Fatal("long draft not retained")
	}
	command(t, m, "leave", "b", "{}")
	if m.account("b").Draft != "" || m.account("a").Draft != "草稿甲" {
		t.Fatal("leave did not clear exactly the departed draft")
	}
}

func TestDiscussionOutsideRecentMessages(t *testing.T) {
	m, a, b := twoRooms(t, Hooks{})
	revision := func() uint64 {
		active := m.snapshot()["active"].(map[string]any)
		value, _ := active["discussionRevision"].(uint64)
		return value
	}
	// The chat snapshot may contain none of the messages in the open discussion.
	before := revision()
	change := &wake.DiscussionChange{ID: "old", State: "paused"}
	m.apply("b", b, page{Discussion: change})
	if revision() != before {
		t.Fatal("unrelated group changed visible discussion")
	}
	m.apply("a", a, page{Discussion: change})
	after := revision()
	if after == before {
		t.Fatal("missing control change outside the latest 100 messages")
	}
	online := true
	m.apply("a", a, page{Online: &online})
	if revision() == after {
		t.Fatal("a reconnected window must check missed discussion events")
	}
}

func TestManagerLatestRevisionAfterBurst(t *testing.T) {
	changes := make(chan uint64, 8)
	m, a, _ := twoRooms(t, Hooks{Changed: func(revision uint64) { changes <- revision }})
	for i := 1; i <= 3; i++ {
		m.apply("a", a, page{Messages: []json.RawMessage{chat(i, "other", "连续群消息")}})
	}
	want := m.snapshot()["revision"].(uint64)
	timeout := time.After(4 * time.Second)
	for {
		select {
		case revision := <-changes:
			if revision < want {
				continue
			}
			state := command(t, m, "state", "", "{}").Value.(map[string]any)
			active := state["active"].(map[string]any)
			if state["revision"].(uint64) < revision || active["cursor"] != "3" || active["unread"] != 3 {
				t.Fatal("published a revision before updating unread state and history")
			}
			return
		case <-timeout:
			t.Fatal("window did not receive latest revision")
		}
	}
}

func TestManagedBranchExclusiveAcrossRooms(t *testing.T) {
	m, roomA, roomB := twoRooms(t, Hooks{})
	a, b, sibling := &localAssistant{}, &localAssistant{}, &localAssistant{}
	m.mu.Lock()
	roomA.assistants = []*localAssistant{a, sibling}
	roomB.assistants = []*localAssistant{b}
	m.mu.Unlock()
	if !m.reserve(a, "A") || !m.reserve(a, "A") || m.reserve(b, "A") || m.reserve(sibling, "A") {
		t.Fatal("managed session was shared")
	}
	if !m.reserve(b, "B") || m.reserve(a, "B") || m.reserve(b, "A") {
		t.Fatal("failed switch lost an existing claim")
	}
	if !m.reserve(a, "") || !m.reserve(b, "A") {
		t.Fatal("removed binding did not release its claim")
	}
}

func TestMentionBoundary(t *testing.T) {
	for text, want := range map[string]bool{
		"@小林": true, "你好，@小林！": true, "这里\n@小林 你好": true,
		"小林": false, "name@小林": false, "@@小林": false, "@小林-助手": false,
		"其他+@小林": false, "@小林.abc": false, "@小林子": false,
	} {
		if mention(text, "小林") != want {
			t.Errorf("mention %q should be %t", text, want)
		}
	}
}
