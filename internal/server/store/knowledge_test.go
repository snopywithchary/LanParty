package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"gorm.io/gorm"
)

func knowledgeJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestKnowledgeLifecycle(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := openTest(t, dir)
	g, err := s.CreateGroup(ctx, "测试群", "alice", "甲")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.JoinGroup(ctx, g.ID, "bob", "乙"); err != nil {
		t.Fatal(err)
	}
	review := func(actor string, data any, want error) any {
		t.Helper()
		v, err := s.ReviewKnowledge(ctx, g.ID, actor, actor, knowledgeJSON(t, data))
		if !errors.Is(err, want) {
			t.Fatalf("review %v: expected %v, got %v", data, want, err)
		}
		return v
	}
	send := func(i int) Message {
		t.Helper()
		in := sample()
		if i > 0 {
			in.Files = nil
		}
		in.Sender = Sender{GroupID: g.ID, MemberID: "alice", Role: "human"}
		in.RequestID = fmt.Sprintf("knowledge-%016d", i)
		m, err := s.Send(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	source := send(0)
	proposal := map[string]any{"action": "propose", "title": "时间戳", "text": "微秒", "projects": "研发A", "sourceIds": []string{source.ID, source.ID}}
	review("outsider", proposal, ErrForbidden)
	first := review("bob", proposal, nil).(KnowledgeItem)
	if first.Status != "待确认" || len(first.SourceIDs) != 1 || !slices.Equal(first.FileIDs, []string{"v1"}) {
		t.Fatal(first)
	}
	approve := map[string]string{"action": "approve", "id": first.ID, "reason": "核对接口"}
	review("bob", approve, ErrForbidden)
	grant := map[string]any{"action": "maintain", "uid": "bob", "enabled": true}
	review("bob", grant, ErrForbidden)
	review("alice", grant, nil)
	review("alice", grant, nil)
	confirmed := review("bob", approve, nil).(KnowledgeItem)
	if confirmed.Version != 1 || confirmed.Status != "已生效" {
		t.Fatal(confirmed)
	}
	review("bob", approve, ErrConflict)
	q1 := send(1)
	proposal["text"] = "纳秒"
	proposal["sourceIds"] = []string{q1.ID}
	second := review("bob", proposal, nil).(KnowledgeItem)
	if second.Status != "待核对" || second.Replaces != first.ID {
		t.Fatal(second)
	}
	grant["enabled"] = false
	review("alice", grant, nil)
	update := map[string]string{"action": "confirm", "id": second.ID, "text": "使用纳秒", "reason": "文档更新"}
	review("bob", update, ErrForbidden)
	next := review("alice", update, nil).(KnowledgeItem)
	if next.Version != 2 || next.Topic != first.Topic || next.Text != "使用纳秒" {
		t.Fatal(next)
	}
	q2 := send(2)
	active, err := s.SearchKnowledge(ctx, g.ID, "bob", json.RawMessage(`{"project":"研发a","q":"纳秒"}`))
	if err != nil {
		t.Fatal(err)
	}
	result := active.(knowledgeQuery)
	if result.CanReview || len(result.Maintainers) != 0 || len(result.Items) != 1 || result.Items[0].ID != second.ID {
		t.Fatal(result)
	}
	review("alice", map[string]string{"action": "retire", "id": second.ID, "reason": "变更"}, nil)
	q3 := send(3)
	s = openTest(t, dir)
	for _, test := range []struct {
		seq     int64
		version int
	}{{source.Seq, 0}, {q1.Seq, 1}, {q2.Seq, 2}, {q3.Seq, 0}} {
		items, err := s.KnowledgeAt(ctx, g.ID, test.seq)
		if err != nil {
			t.Fatal(err)
		}
		if test.version == 0 {
			if len(items) != 0 {
				t.Fatalf("leaked future or closed knowledge %v", items)
			}
			continue
		}
		if len(items) != 1 || items[0].Version != test.version || items[0].Status != "已生效" || items[0].Until != 0 || items[0].ReplacedBy != "" || items[0].CloseReason != "" {
			t.Fatalf("wrong snapshot at seq %d: %v", test.seq, items)
		}
	}
	history, err := s.SearchKnowledge(ctx, g.ID, "alice", json.RawMessage(`{"history":true}`))
	if err != nil {
		t.Fatal(err)
	}
	items := history.(knowledgeQuery).Items
	if len(items) != 2 || items[0].Reason != "文档更新" || items[0].CloseReason != "变更" || items[1].ReplacedBy != items[0].ID || items[1].Status != "已替代" {
		t.Fatal(items)
	}
	ids, err := s.KnowledgeMatches(ctx, g.ID, "a", "已替代")
	if err != nil || !ids[source.ID] || ids[q1.ID] {
		t.Fatal(ids, err)
	}
	var rows []knowledgeRow
	if err = s.db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if bytes.Contains(r.Payload, []byte("时间戳")) || bytes.Contains(r.Payload, []byte("研发A")) {
			t.Fatal("plaintext knowledge stored")
		}
	}
}

func TestKnowledgeSummaryAndMerge(t *testing.T) {
	s := openTest(t, t.TempDir())
	ctx := t.Context()
	g, err := s.CreateGroup(ctx, "测试", "u", "甲")
	if err != nil {
		t.Fatal(err)
	}
	source := func(group string, i int) string {
		t.Helper()
		m, err := s.Send(ctx, Input{Sender: Sender{GroupID: group, MemberID: "u", Role: "human"}, RequestID: fmt.Sprintf("human-%016d", i), Text: "旧记录"})
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	a, b, c := source(g.ID, 1), source(g.ID, 2), source("other", 3)
	add := func(ids ...string) error {
		var rows []json.RawMessage
		for _, id := range ids {
			rows = append(rows, knowledgeJSON(t, map[string]any{"action": "approve", "status": "已生效", "sourceIds": []string{id}, "title": "结论", "text": "可见内容"}))
		}
		return s.db.Transaction(func(tx *gorm.DB) error { return s.addSummaryCandidates(tx, g.ID, rows) })
	}
	if err = add(a, c); !errors.Is(err, ErrInvalid) {
		t.Fatal("cross-group source", err)
	}
	if err = add(a, b); err != nil {
		t.Fatal(err)
	}
	list, err := s.SearchKnowledge(ctx, g.ID, "u", json.RawMessage(`{"history":true}`))
	if err != nil {
		t.Fatal(err)
	}
	items := list.(knowledgeQuery).Items
	if len(items) != 2 || items[0].Status != "待确认" || items[1].Author != "自动摘要" {
		t.Fatal(items)
	}
	if out, err := s.KnowledgeAt(ctx, g.ID, 3); err != nil || len(out) != 0 {
		t.Fatal(out, err)
	}
	approved, err := s.ReviewKnowledge(ctx, g.ID, "u", "甲", knowledgeJSON(t, map[string]string{"action": "approve", "id": items[1].ID, "merge": items[0].ID}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(approved.(KnowledgeItem).SourceIDs, []string{a, b}) {
		t.Fatal(approved)
	}
	filtered, err := s.SearchKnowledge(ctx, g.ID, "u", knowledgeJSON(t, map[string]string{"source": b}))
	if err != nil || len(filtered.(knowledgeQuery).Items) != 1 {
		t.Fatal(filtered, err)
	}
	if _, err = s.SearchKnowledge(ctx, g.ID, "outsider", nil); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if err = s.EndGroup(ctx, g.ID, "u"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SearchKnowledge(ctx, g.ID, "u", nil); !errors.Is(err, ErrEnded) {
		t.Fatal(err)
	}
}
