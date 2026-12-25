package task

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"tongpin.local/lan/internal/desktop/wake"
)

func TestHistoryToolsBoundToQuestion(t *testing.T) {
	q := question()
	q.DiscussionID = "topic"
	q2 := q
	q2.ID, q2.Cursor = "other", "125"
	batch := []wake.Message{q, q2}
	ctx := t.Context()
	root := t.TempDir()
	var requests int
	task, err := Prepare(ctx, root, "助手", batch, func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		var in struct {
			ID, Before, Since, Q string
			Limit                int
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		if op == "context.get" {
			return json.RawMessage(`{"messages":[]}`), nil
		}
		requests++
		switch op {
		case "poll":
			if in.Before != "121" || in.Limit != 2 {
				t.Fatalf("bad page %s", raw)
			}
			return json.RawMessage(`{"uid":"private-id","members":[{"uid":"private-id"}],"next":"119","messages":[{"id":"a","cursor":"119","text":"first","files":[{"id":"aaaaaaaaaaaaaaaaaaaaaa","name":"../report.md","size":10,"type":"text/plain","digest":"secret-digest"}]},{"id":"b","cursor":"120","text":"second"},{"cursor":"123","text":"future"}]}`), nil
		case "history.search":
			if in.Q != "接口" || in.Before != "125" {
				t.Fatalf("bad search %s", raw)
			}
			return json.RawMessage(`[{"cursor":"126","text":"future"},{"cursor":"124","text":"最新接口","uid":"private-id","matches":[{"digest":"secret-digest"}]},{"cursor":"120","text":"早期接口"}]`), nil
		case "discussion.get":
			if in.ID != q.ID {
				t.Fatal("caller changed discussion")
			}
			start, _ := strconv.Atoi(in.Since)
			var page []wake.Message
			for i := start + 1; i <= min(124, start+100); i++ {
				page = append(page, wake.Message{ID: fmt.Sprint(i), Cursor: fmt.Sprint(i), UID: "private-id", DiscussionID: "topic", Text: fmt.Sprintf("row-%d", i)})
			}
			return json.Marshal(map[string]any{"id": "topic", "messages": page, "next": page[len(page)-1].Cursor})
		default:
			t.Fatal("unexpected call", op)
			return nil, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	page := func(name string, args map[string]any) historyResult {
		t.Helper()
		value := tool(t, task, batch, name, args)
		for _, secret := range []string{"private-id", "secret-digest", "future", "../", "row-122"} {
			if strings.Contains(value.Text, secret) {
				t.Fatal("leaked data", secret)
			}
		}
		var out historyResult
		if err := json.Unmarshal([]byte(value.Text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	p := page(getMessages, map[string]any{"source": "121", "limit": 2})
	if p.Next != "119" || len(p.Messages) != 2 || p.Messages[0]["text"] != "first" || p.Messages[1]["text"] != "second" {
		t.Fatal("history page", p)
	}
	info := tool(t, task, batch, listAttachments, map[string]string{"messageId": "a"})
	if !strings.Contains(info.Text, firstID) || strings.Contains(info.Text, "../") || strings.Contains(info.Text, "digest") {
		t.Fatal("incorrect metadata", info.Text)
	}
	p = page(searchHistory, map[string]any{"source": "125", "query": " 接口 ", "limit": 1})
	if p.Next != "124" || len(p.Messages) != 1 || p.Messages[0]["text"] != "最新接口" {
		t.Fatal("search", p)
	}
	cursor := ""
	var ids []string
	for i := 0; i < 9; i++ {
		p = page(getDiscussion, map[string]any{"source": "121", "cursor": cursor, "limit": 17})
		for _, m := range p.Messages {
			ids = append(ids, m["id"].(string))
		}
		if p.Next == "" {
			break
		}
		if p.Next == cursor {
			t.Fatal("stalled cursor")
		}
		cursor = p.Next
	}
	if len(ids) != 121 {
		t.Fatal("discussion incomplete", len(ids))
	}
	for i, id := range ids {
		if id != strconv.Itoa(i+1) {
			t.Fatal("discussion skipped or duplicated rows")
		}
	}
	count := requests
	for _, x := range []struct{ name, args string }{
		{getMessages, `{}`}, {getMessages, `{"source":"999"}`}, {getMessages, `{"source":"121","cursor":"122"}`},
		{getMessages, `{"source":"121","cursor":"-1"}`}, {getMessages, `{"source":"121","limit":101}`},
		{getMessages, `{"source":"121","limit":null}`}, {getMessages, `{"source":"125","Source":"121"}`},
		{getMessages, `{"source":"121","limit":0}`}, {getMessages, `{"source":"121","roomId":"other"}`},
		{searchHistory, `{"source":"121","query":" "}`}, {getDiscussion, `{"source":"121","id":"other"}`},
		{getDiscussion, `{"source":"121","cursor":"121"}`}, {getDiscussion, `null`}, {"send", `{}`},
		{listAttachments, `{"messageId":"other-group"}`}, {readAttachment, `{"attachmentId":"bbbbbbbbbbbbbbbbbbbbbb"}`},
	} {
		if _, e := task.Tool(ctx, batch, x.name, json.RawMessage(x.args), nil); e == nil {
			t.Fatal("invalid tool request accepted", x)
		}
	}
	if requests != count {
		t.Fatal("invalid request reached server")
	}
	if items, e := os.ReadDir(root); e != nil || len(items) > 0 {
		t.Fatal("history touched disk")
	}
}

func TestHistoryWindowPreservesClippedRows(t *testing.T) {
	q := question()
	var ids []int
	task := newTask(t.Context(), t.TempDir(), func(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		var p struct{ Before string }
		if op != "poll" || json.Unmarshal(raw, &p) != nil {
			t.Fatal("bad query")
		}
		rows := []wake.Message{}
		before := int(number(p.Before))
		for n := 115; n < before; n++ {
			rows = append(rows, wake.Message{Cursor: fmt.Sprint(n), ID: fmt.Sprint(n), Text: strings.Repeat("图", 3900)})
		}
		return json.Marshal(history{Messages: rows})
	})
	defer task.Close()
	cursor := ""
	for i := 0; i < 8; i++ {
		out := tool(t, task, []wake.Message{q}, getMessages, map[string]string{"cursor": cursor})
		var page historyResult
		if json.Unmarshal([]byte(out.Text), &page) != nil {
			t.Fatal("invalid page")
		}
		for _, m := range page.Messages {
			n, _ := strconv.Atoi(m["id"].(string))
			ids = append(ids, n)
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []int{115, 116, 117, 118, 119, 120}) {
		t.Fatal("page data lost", ids)
	}
}
