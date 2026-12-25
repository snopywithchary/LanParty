package wake

import "testing"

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
