package wake

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestGroupQueueScopeAndApprovals(t *testing.T) {
	cfg := testConfig(t)
	q := New(t.Context(), cfg)
	defer q.Cancel()
	if err := q.Pause(true); err != nil {
		t.Fatal(err)
	}
	first := question("first", user)
	pending := question("pending", lin)
	pending.Text = "@采集助手 请修改测试文档"
	if !q.Accept(first, true) || !q.Accept(pending, true) {
		t.Fatal("missing group inputs")
	}
	if err := q.Local(Message{ID: "local", Role: "local", Text: "私有输入"}, nil); err != nil {
		t.Fatal(err)
	}
	if !q.Accept(question("last", user), true) {
		t.Fatal("second input")
	}
	active, public, paused := q.GroupSnapshot()
	if !paused || len(active) != 0 || len(public) != 3 || public[0].Assistants != nil || public[1].Operation != "pending" || public[2].ID != "last" {
		t.Fatal(public)
	}
	if q.MoveGroup("local", "first", 0) == nil || q.MoveGroup("pending", "first", 0) == nil || q.MoveGroup("first", "old", 1) == nil {
		t.Fatal("accepted a hidden or stale target")
	}
	if err := q.RemoveGroup("local", false); err == nil {
		t.Fatal("local cancel")
	}
	if _, _, err := q.ClaimGroup("local"); err == nil {
		t.Fatal("local insertion")
	}
	if err := q.MoveGroup("last", "first", 0); err != nil {
		t.Fatal(err)
	}
	list, _ := q.Snapshot()
	if list[0].ID != "last" || list[1].ID != "pending" || list[2].ID != "local" || list[3].ID != "first" {
		t.Fatal(list)
	}
	if err := q.ApproveOperation("pending"); err != nil {
		t.Fatal(err)
	}
	if err := q.RemoveGroup("pending", true); err == nil {
		t.Fatal("stale rejection cancelled approved input")
	}
	_, visible, _ := q.GroupSnapshot()
	if visible[2].ID != "pending" || visible[2].Operation != "approved" {
		t.Fatal("approval must join at tail", visible)
	}
	_, release, err := q.ClaimGroup("first")
	if err != nil {
		t.Fatal(err)
	}
	if q.RemoveGroup("first", false) == nil {
		t.Fatal("withdrawn while inserting")
	}
	if err = q.Remove(""); err != nil {
		t.Fatal(err)
	}
	list, _ = q.Snapshot()
	if len(list) != 1 || list[0].ID != "first" {
		t.Fatal("clear must preserve the reserved input", list)
	}
	if err = release(false); err != nil || q.RemoveGroup("first", false) != nil || q.RemoveGroup("first", false) == nil {
		t.Fatal("failed to release reservation", err)
	}
}

func TestGroupRequestRouting(t *testing.T) {
	cfg := testConfig(t)
	for text, want := range map[string]string{
		"请帮我修改测试脚本": "pending", "按昨天的方案处理": "",
		"如何运行脚本？": "", "请说明更新流程": "", "运行日志里的错误是什么意思？": "",
		"帮我把说明文档更新一下": "pending", "请核对发布清单": "",
	} {
		m := question("req", user)
		m.Text = "@采集助手 " + text
		m.Operation = "owner"
		if classifyOperation(&m, cfg) || m.Operation != want {
			t.Errorf("%s got %q, want %q", text, m.Operation, want)
		}
	}
}
func TestGroupWithdrawOrDispatch(t *testing.T) {
	for i := 0; i < 24; i++ {
		cfg := testConfig(t)
		var ran atomic.Int32
		cfg.Run = func(context.Context, []Message, *Invite) error { ran.Add(1); return nil }
		q := New(t.Context(), cfg)
		if q.Pause(true) != nil || !q.Accept(question("request", user), true) {
			t.Fatal("prepare")
		}
		withdrawn := make(chan bool, 1)
		go func() { withdrawn <- q.RemoveGroup("request", false) == nil }()
		if err := q.Pause(false); err != nil {
			t.Fatal(err)
		}
		removed := <-withdrawn
		q.Wait()
		if removed && ran.Load() != 0 || !removed && ran.Load() != 1 {
			t.Fatal(removed, ran.Load())
		}
		q.Cancel()
	}
}

func TestGroupGrantIsolation(t *testing.T) {
	owner := Message{UID: "owner", Role: "human", Operation: "owner"}
	guest := Message{UID: "guest", Role: "human"}
	approved := Message{UID: "guest", Role: "human", Operation: "approved"}
	if !CanInsert(owner, owner) || !CanInsert(guest, guest) || CanInsert(owner, guest) || CanInsert(approved, guest) || CanInsert(guest, approved) {
		t.Fatal("mixed operation scopes")
	}
	cfg := testConfig(t)
	m := question("multi", user)
	m.UID = "owner"
	m.Text = "@采集助手 /优先 问题，@其他助手 继续"
	if classifyOperation(&m, cfg) || m.Operation != "owner" {
		t.Fatal("mixed mentions must keep owner permissions without taking priority")
	}
}
