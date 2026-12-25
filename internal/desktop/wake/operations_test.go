package wake

import (
	"testing"

	"tongpin.local/lan/internal/protocol"
)

func TestSingleOperationGrant(t *testing.T) {
	cfg := testConfig(t)
	q := New(t.Context(), cfg)
	defer q.Cancel()
	q.Pause(true)
	m := question("request", user)
	m.Text = "@采集助手 请运行测试脚本"
	m.Operation = "approved"
	if !q.Accept(m, true) {
		t.Fatal("missing application")
	}
	list, _ := q.Snapshot()
	if list[0].Operation != "pending" || OperationAllowed(list[0], cfg) {
		t.Fatal("trusted wire")
	}
	if err := q.ApproveOperation(m.ID); err != nil {
		t.Fatal(err)
	}
	if q.ApproveOperation(m.ID) == nil {
		t.Fatal("duplicate approval")
	}
	m.ID = "second"
	q.Accept(m, true)
	list, paused := q.Snapshot()
	if !paused || !OperationAllowed(list[0], cfg) || OperationAllowed(list[1], cfg) {
		t.Fatal("grant escaped request")
	}
	// A legacy reply is not a local queue command, even for the original sender.
	for _, other := range []Message{question("cancel", lin), question("mine", user)} {
		other.Text = "@采集助手 /撤回申请"
		other.ReplyTo = "request"
		if q.Accept(other, true) {
			t.Fatal("remote withdrawal was processed")
		}
	}
	list, _ = q.Snapshot()
	if len(list) != 2 || list[0].ID != "request" || list[0].Operation != "approved" || list[1].Operation != "pending" {
		t.Fatal("a remote message changed the queue", list)
	}
	if q.RemoveGroup("request", false) != nil || q.RemoveGroup("second", true) != nil {
		t.Fatal("owner cannot cancel or reject")
	}
}
func TestOwnerOperationIdentity(t *testing.T) {
	cfg := testConfig(t)
	m := question("mine", user)
	m.UID = "owner"
	m.Text = "@采集助手 /优先 执行脚本"
	if !classifyOperation(&m, cfg) || !OperationAllowed(m, cfg) || m.Operation != "owner" {
		t.Fatal(m)
	}
	original := cfg.UID
	cfg.UID = "other-bot"
	if OperationAllowed(m, cfg) {
		t.Fatal("revocation")
	}
	cfg.UID = original
	m.Role = "bot"
	m.UID = "owner-bot-2"
	m.Text = "@采集助手 运行脚本"
	classifyOperation(&m, cfg)
	if m.Operation != "pending" {
		t.Fatal("owner bot inherited authority")
	}
}

func TestOwnerMentionPositionAndCount(t *testing.T) {
	cfg := testConfig(t)
	cfg.UID = protocol.AssistantUID("owner", protocol.NewAssistantID())
	for _, text := range []string{
		"@采集助手 请新建文件", "请新建文件 @采集助手", "请 @采集助手 新建文件",
		"请 @采集助手 和 @显示助手 核对", "@显示助手 请核对，@采集助手",
		"请 @采集助手 核对 @采集助手", "（@采集助手）请核对", "@采集助手",
	} {
		m := Message{Role: "human", UID: "owner", Text: text, Operation: "approved"}
		if classifyOperation(&m, cfg) || m.Operation != "owner" || !OperationAllowed(m, cfg) {
			t.Errorf("owner %q: %q", text, m.Operation)
		}
	}
	for _, tc := range []struct{ role, uid, text, want string }{
		{"human", "owner", "请检查 @采集助手A", ""},
		{"human", "owner", "mail@采集助手", ""},
		{"human", "owner", "@显示助手 请修改脚本", ""},
		{"human", "guest", "@采集助手 请修改脚本", "pending"},
		{"human", "guest", "修改脚本 @采集助手", ""},
		{"human", "guest", "@采集助手 修改脚本 @显示助手", ""},
		{"bot", protocol.AssistantUID("owner", protocol.NewAssistantID()), "@采集助手 请修改脚本", "pending"},
		{"bot", "owner-bot", "修改脚本 @采集助手", ""},
	} {
		m := Message{Role: tc.role, UID: tc.uid, Text: tc.text, Operation: "owner"}
		if classifyOperation(&m, cfg) || m.Operation != tc.want {
			t.Errorf("%+v got %q", tc, m.Operation)
		}
	}
}

func TestOwnerPermissionPerMentionedAssistant(t *testing.T) {
	owner := Member{Role: "human", Name: "小陈", UID: "owner"}
	second := Member{Role: "bot", Name: "记录助手", UID: protocol.AssistantUID(owner.UID, protocol.NewAssistantID()), By: owner.Name}
	members := []Member{owner, self, second, peer}
	m := question("shared", owner)
	m.Assistants = nil
	m.Text = "请核对 @采集助手 和 @记录助手 的结果，@sample-AI助手"
	for _, bot := range []Member{self, second, peer} {
		cfg := testConfig(t)
		cfg.Name, cfg.UID, cfg.AllMembers = bot.Name, bot.UID, true
		cfg.Members = func() []Member { return members }
		q := New(t.Context(), cfg)
		defer q.Cancel()
		if q.Pause(true) != nil || !q.Accept(m, true) || q.Accept(m, true) {
			t.Fatal("unexpected admission", bot.Name)
		}
		list, _ := q.Snapshot()
		if len(list) != 1 || (list[0].Operation == "owner") != (bot.UID != peer.UID) || !OperationAllowed(list[0], cfg) {
			t.Fatal("grant escaped its assistant", bot.Name, list)
		}
	}
}
