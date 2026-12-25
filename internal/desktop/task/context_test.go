package task

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"tongpin.local/lan/internal/desktop/wake"
)

func TestGroupPromptDropsRoomWindowAndKeepsHistoryTool(t *testing.T) {
	m := question()
	reads := 0
	call := func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		switch op {
		case "context.get":
			return json.RawMessage(`{"messages":[{"cursor":"120","id":"other","text":"无关群消息"}],"next":"91",
				"reference":{"uncovered":32,"evidence":[{"id":"other","text":"关键词命中内容"}],
				"summary":{"text":"不应携带的摘要"},"knowledge":[{"title":"助手","text":"无关知识","version":1}]}}`), nil
		case "poll":
			reads++
			var args struct{ Before string }
			if json.Unmarshal(raw, &args) != nil || args.Before != m.Cursor {
				t.Fatal("first page skipped the nearest messages", string(raw))
			}
			return json.RawMessage(`{"messages":[{"cursor":"120","id":"other","text":"无关群消息"}]}`), nil
		default:
			t.Fatal("unexpected fetch", op)
			return nil, nil
		}
	}
	task, err := Prepare(t.Context(), t.TempDir(), "助手", []wake.Message{m}, call)
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	for _, hidden := range []string{"无关群消息", "关键词命中内容", "不应携带的摘要", "无关知识", "earlierCursor", `"recent"`} {
		if strings.Contains(task.Prompt, hidden) {
			t.Fatal("unexpected group context", hidden)
		}
	}
	if task.Prompt != "[群聊][甲][只读]\n请阅读接口.md" || reads != 0 {
		t.Fatal("question missing or preloaded more history")
	}
	page := tool(t, task, []wake.Message{m}, getMessages, map[string]any{})
	if !strings.Contains(page.Text, "无关群消息") || reads != 1 {
		t.Fatal("history not available on demand")
	}
}

func TestMergedPromptSharesOnlyVisibleDiscussion(t *testing.T) {
	first := question()
	first.ReplyTo, first.DiscussionID = "direct", "root"
	second := wake.Message{ID: "followup", Cursor: "122", Text: "@助手 补充接口", ReplyTo: first.ID, DiscussionID: "root"}
	rows := []wake.Message{
		{ID: "root", Text: "最初问题"},
		{ID: "mid", Text: "中段讨论"},
		{ID: "recent", Text: "最近补充"},
		{ID: "direct", Text: "截断的引用"},
	}
	batch := []wake.Message{first, second}
	prepare := func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		var args struct{ ID string }
		if op != "context.get" || json.Unmarshal(raw, &args) != nil {
			t.Fatal("unexpected lookup")
		}
		ref := references{Discussion: rows, Knowledge: []knowledge{
			{Title: "接口", Text: "已生效的结论", Version: 2, Sources: []string{"root"}},
			{Title: "其他话题", Text: "不匹配的内容"},
		}}
		q := wake.Message{ID: "direct", Cursor: "120", Text: "完整引用正文"}
		if args.ID == second.ID {
			q = first
			ref.Discussion = append(slices.Clone(rows), first)
		}
		return json.Marshal(history{Messages: []wake.Message{q}, Quote: &q, Reference: ref})
	}
	task, err := Prepare(t.Context(), t.TempDir(), "助手", batch, prepare)
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	for _, once := range []string{"最初问题", "最近补充", "完整引用正文", "请阅读接口.md", "补充接口", "已生效的结论"} {
		if strings.Count(task.Prompt, once) != 1 {
			t.Fatal("missing or duplicated text", once)
		}
	}
	for _, hidden := range []string{"截断的引用", "不匹配的内容", "中段讨论"} {
		if strings.Contains(task.Prompt, hidden) {
			t.Fatal("unexpected excerpt", hidden)
		}
	}
	for _, want := range []string{"[问题1 source=121]", "[问题2 source=122]", "引用 问题1", "知识 接口 v2", "讨论", "来源 root"} {
		if !strings.Contains(task.Prompt, want) {
			t.Fatalf("missing %s in %s", want, task.Prompt)
		}
	}
}

func TestCompactScopes(t *testing.T) {
	for _, tc := range []struct{ role, op, expected string }{{"human", "owner", "[本人]"}, {"human", "", "[只读]"}, {"bot", "", "[助手][只读]"}, {"human", "approved", "[本次已授权]"}} {
		m := question()
		m.Role = tc.role
		m.Operation = tc.op
		m.Text = "@助手 1"
		p, err := Prepare(t.Context(), t.TempDir(), "助手", []wake.Message{m}, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage("{\"messages\":[],\"assistants\":[{\"role\":\"bot\",\"name\":\"助手\"},{\"role\":\"bot\",\"name\":\"其他\"}]}"), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if p.Prompt != "[群聊][甲]"+tc.expected+"\n1" {
			t.Fatal(p.Prompt)
		}
		p.Close()
	}
	task, err := PrepareLocal(t.Context(), t.TempDir(), wake.Message{Text: "检查"}, nil)
	if err != nil || task.Prompt != "[本机]\n检查" {
		t.Fatal(err)
	}
}
