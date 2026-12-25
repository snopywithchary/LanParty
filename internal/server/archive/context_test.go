package archive

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"tongpin.local/lan/internal/server/store"
)

func TestContextTextAndFileLimits(t *testing.T) {
	for _, q := range []string{"旧版 old-spec.md", "请看spec.md.bak", "log.spec.md", "spec.md_1"} {
		if refersTo(q, "spec.md") {
			t.Fatalf("partial filename matched in %q", q)
		}
	}
	if !refersTo("old-spec.md，另请阅读spec.md。", "spec.md") {
		t.Fatal("missed the second, exact mention")
	}
	var hits []fileHit
	for n := int64(25); n > 0; n-- {
		hits = append(hits, fileHit{ts: n, file: store.File{ID: rand.Text(), Name: "版本.txt"}})
	}
	matches, ambiguous := groupFiles(hits)
	if len(matches) != 0 || len(ambiguous) != 1 || len(ambiguous[0]) != 20 || ambiguous[0][0]["ts"] != int64(6) || ambiguous[0][19]["ts"] != int64(25) {
		t.Fatal("expected the latest 20 versions only")
	}
	remaining := 61
	if got := clipText(strings.Repeat("😀", 40), 800, &remaining); len([]rune(got)) != 30 || remaining != 1 {
		t.Fatal("clip must preserve a complete surrogate pair")
	}
	if got := clipText(strings.Repeat("中", 80), 800, &remaining); len([]rune(got)) != 60 {
		t.Fatal("lost the minimum excerpt after exhausting the budget")
	}
}

func TestQuestionContext(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	group, err := db.CreateGroup(ctx, "测试", "owner", "甲")
	if err != nil {
		t.Fatal(err)
	}
	send := func(text, reply string, names ...string) store.Message {
		t.Helper()
		in := store.Input{Sender: store.Sender{GroupID: group.ID, MemberID: "owner", Role: "human"}, RequestID: rand.Text(), From: "甲", Text: text, ReplyTo: reply}
		for _, name := range names {
			in.Files = append(in.Files, store.Attachment{ID: rand.Text(), Name: name, Data: []byte(text)})
		}
		m, err := db.Send(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	approve := func(source, value string) {
		t.Helper()
		review := func(d map[string]any) any {
			data, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			result, err := db.ReviewKnowledge(ctx, group.ID, "owner", "甲", data)
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		k := review(map[string]any{"action": "propose", "title": "时间戳", "text": value, "sourceIds": []string{source}}).(store.KnowledgeItem)
		review(map[string]any{"action": "approve", "id": k.ID, "reason": "更新"})
	}
	source := send("来源", "", "版本.txt", "spec.md", "引用.txt", "直传.txt")
	quote := send("原帖", "", "另一个文件.txt", "引用.txt")
	approve(source.ID, "微秒")
	for i := 0; i < 117; i++ {
		send("普通消息", "")
	}
	related := send("时间戳"+strings.Repeat("文", 900), "", "接口.md", "版本.txt")
	q := send("时间戳请读接口.MD、版本.txt、引用.txt、直传.txt、old-spec.md、spec.md.bak", quote.ID, "直传.txt")
	newer := send("时间戳未来资料", "", "接口.md")
	if related.Seq != 120 || q.Seq != 121 || newer.Seq != 122 {
		t.Fatal("incorrect sequence for delayed question")
	}
	approve(newer.ID, "纳秒")
	if _, err := Context(ctx, db, "another", q.ID); !errors.Is(err, store.ErrMissing) {
		t.Fatalf("cross-group access: %v", err)
	}
	got, err := Context(ctx, db, group.ID, q.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, later := range []string{newer.ID, newer.Text, "纳秒", q.ID} {
		if strings.Contains(string(raw), later) {
			t.Fatal("context includes the question or a later record")
		}
	}
	type row struct {
		ID, Cursor, Text string
		Files            []struct{ ID, Name string }
	}
	var page struct {
		Messages, Matches []row
		Quote             row
		Next              string
		Reference         struct {
			Knowledge []struct {
				Text    string
				Version int
				Sources []string
			}
			Evidence  []row
			Ambiguous [][]struct{ Name string }
			Uncovered int
		}
	}
	if err = json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	ref := page.Reference
	if len(page.Messages) != 30 || page.Next != "91" || page.Messages[0].Cursor != page.Next || page.Messages[29].ID != related.ID || len([]rune(page.Messages[29].Text)) != 800 || ref.Uncovered != 90 {
		t.Fatal("recent history, cursor or uncovered count is incorrect")
	}
	if page.Quote.ID != quote.ID || len(page.Quote.Files) != 2 || len(page.Matches) != 1 || len(page.Matches[0].Files) != 1 || page.Matches[0].Files[0].ID != related.Files[0].ID {
		t.Fatal("quoted or directly attached files incorrectly resolved through history")
	}
	file, err := db.LoadAttachment(ctx, group.ID, page.Matches[0].Files[0].ID, "")
	if err != nil || string(file.Data) != related.Text {
		t.Fatal("delayed question must download version 120", err)
	}
	if len(ref.Ambiguous) != 1 || len(ref.Ambiguous[0]) != 2 || ref.Ambiguous[0][0].Name != "版本.txt" {
		t.Fatal("ambiguous versions were not preserved")
	}
	if len(ref.Knowledge) != 1 || ref.Knowledge[0].Text != "微秒" || ref.Knowledge[0].Version != 1 || len(ref.Knowledge[0].Sources) != 1 || ref.Knowledge[0].Sources[0] != source.ID {
		t.Fatal("wrong knowledge version")
	}
	if len(ref.Evidence) != 2 || ref.Evidence[0].ID != source.ID || ref.Evidence[1].ID != related.ID || len([]rune(ref.Evidence[1].Text)) != 500 {
		t.Fatal("expected cited evidence first and truncated related message second")
	}
	first, err := Context(ctx, db, group.ID, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, empty := range []string{`"messages":[]`, `"next":null`, `"matches":[]`, `"evidence":[]`, `"ambiguous":[]`, `"knowledge":[]`} {
		if !strings.Contains(string(data), empty) {
			t.Fatalf("missing %s for first message", empty)
		}
	}
}
