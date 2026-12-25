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
	if !strings.Contains(task.Prompt, m.Text) || reads != 0 {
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
	for _, once := range []string{"最初问题", "最近补充", "完整引用正文", first.Text, second.Text, "已生效的结论"} {
		if strings.Count(task.Prompt, once) != 1 {
			t.Fatal("missing or duplicated text", once)
		}
	}
	for _, hidden := range []string{"截断的引用", "不匹配的内容", "中段讨论"} {
		if strings.Contains(task.Prompt, hidden) {
			t.Fatal("unexpected excerpt", hidden)
		}
	}
	var data struct {
		Questions []struct {
			Source, Quote    string
			Discussion       []string
			KnowledgeIndexes []int
		}
		Messages map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(task.Prompt[strings.LastIndex(task.Prompt, "\n")+1:]), &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Messages) != 3 || len(data.Questions) != 2 {
		t.Fatal("wrong number of questions or shared messages")
	}
	for i, q := range data.Questions {
		if q.Source != batch[i].Cursor || q.Quote != batch[i].ReplyTo || !slices.Equal(q.KnowledgeIndexes, []int{0}) ||
			!slices.Equal(q.Discussion, [][]string{{"root", "recent"}, {"root", "direct"}}[i]) {
			t.Fatal("mixed source boundaries", i)
		}
	}
}
