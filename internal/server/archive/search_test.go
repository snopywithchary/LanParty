package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"tongpin.local/lan/internal/server/store"
)

func searchStore(t *testing.T) (*store.Store, *Index, store.Group) {
	t.Helper()
	db, err := store.Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	group, err := db.CreateGroup(t.Context(), "联调", "uid1", "甲")
	if err != nil {
		t.Fatal(err)
	}
	return db, New(db), group
}

func publish(t *testing.T, db *store.Store, group string, n int, files ...store.Attachment) store.Message {
	t.Helper()
	m, err := db.Send(t.Context(), store.Input{Sender: store.Sender{GroupID: group, MemberID: "uid1", Role: "human"}, From: "甲", RequestID: fmt.Sprintf("request-%012d", n), Text: fmt.Sprintf("联调进度 %03d", n), Files: files})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSearchVersions(t *testing.T) {
	db, idx, g := searchStore(t)
	ctx := t.Context()
	lookup := func(q string) []Hit {
		t.Helper()
		hits, err := idx.Search(ctx, g.ID, json.RawMessage(q))
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}
	old := publish(t, db, g.ID, 1, store.Attachment{ID: "original", Name: "接口.MD", Data: []byte("标题\r\n\n\nCafe\u0301 同步INDEX")})
	first := lookup(`{"q":"CafÉ 同步index","start":"","end":"","before":null}`)
	if len(first) != 1 || len(first[0].Matches) != 1 {
		t.Fatalf("first %+v", first)
	}
	match := first[0].Matches[0]
	if match.Line != 4 || match.ID != "original" || match.Digest != old.Files[0].Digest || !strings.Contains(match.Excerpt, "Café 同步INDEX") {
		t.Fatal(match)
	}
	second := publish(t, db, g.ID, 2, store.Attachment{ID: "new", Name: "接口.md", Data: []byte("修订")}, store.Attachment{ID: "json", Name: "数据.JSON", Data: []byte("{\n\"name\":\"MyProject\"}")}, store.Attachment{ID: "bad", Name: "无效.txt", Data: []byte{0xff, 0xfe}})
	versions := lookup(`{"filename":"接口.md"}`)
	if len(versions) != 2 || versions[0].Matches[0].ID != "new" || versions[1].Matches[0].ID != "original" {
		t.Fatal(versions)
	}
	if got := lookup(`{"q":"MYPROJECT"}`); len(got) != 1 || got[0].Matches[0].Line != 2 {
		t.Fatal(got)
	}
	if got := lookup(`{"q":"无效"}`); len(got) != 1 || got[0].Matches[0].Excerpt != "仅有文件信息" {
		t.Fatal(got)
	}
	raw, err := db.ReadFile(ctx, g.ID, second.ID, "bad")
	if err != nil || string(raw) != "\xff\xfe" {
		t.Fatal(raw, err)
	}
	if got := lookup(`{"q":"甲","from":"乙"}`); len(got) != 0 {
		t.Fatal(got)
	}
	if got := lookup(`{"q":"甲","from":"甲"}`); len(got) != 2 {
		t.Fatal(got)
	}
	if got := lookup(fmt.Sprintf(`{"start":%d}`, second.TS+1)); len(got) != 0 {
		t.Fatal(got)
	}
	if got, total := idx.Progress(g.ID); got != 2 || total != 2 {
		t.Fatal(got, total)
	}
	idx.Forget(g.ID)
	if got, total := idx.Progress(g.ID); got != 0 || total != 0 {
		t.Fatal(got, total)
	}
	idx.budget = 1
	if got := lookup(`{"q":"同步"}`); len(got) != 1 || got[0].Message.ID != old.ID {
		t.Fatal(got)
	}
}

func TestBuildIndependentOfBrowsing(t *testing.T) {
	db, idx, group := searchStore(t)
	ctx := t.Context()
	publish(t, db, group.ID, 1, store.Attachment{ID: "body", Name: "资料.txt", Data: []byte("正文")})
	if hits, err := idx.Search(ctx, group.ID, json.RawMessage(`{}`)); err != nil || len(hits) != 1 {
		t.Fatal(hits, err)
	}
	if info, err := idx.Facets(ctx, group.ID, json.RawMessage(`{"kind":"file"}`)); err != nil || info.Total != 1 {
		t.Fatal(info, err)
	}
	if done, total := idx.Progress(group.ID); done != 0 || total != 0 {
		t.Fatal("blank browse built the attachment index", done, total)
	}
	if err := idx.Build(ctx, group.ID); err != nil {
		t.Fatal(err)
	}
	if done, total := idx.Progress(group.ID); done != 1 || total != 1 {
		t.Fatal("missing build progress", done, total)
	}
	v, _ := idx.groups.Load(group.ID)
	r := v.(*roomIndex)
	if len(r.recent) != 1 || r.recent[0].files[0].text != "正文" {
		t.Fatal("build skipped attachment contents")
	}
	publish(t, db, group.ID, 2)
	if err := idx.Build(ctx, group.ID); err != nil {
		t.Fatal(err)
	}
	if done, total := idx.Progress(group.ID); done != 2 || total != 2 || len(r.recent) != 2 {
		t.Fatal("incremental build", done, total)
	}
	if err := idx.Build(ctx, ""); !errors.Is(err, store.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestSearchPagingAndLocate(t *testing.T) {
	db, idx, g := searchStore(t)
	ctx := t.Context()
	var target string
	for i := 1; i <= 105; i++ {
		m := publish(t, db, g.ID, i)
		if i == 60 {
			target = m.ID
		}
	}
	publish(t, db, "2222222222", 1)
	page, err := idx.Search(ctx, g.ID, json.RawMessage(`{"q":"联调"}`))
	if err != nil || len(page) != 50 || page[0].Message.Seq != 105 || page[49].Message.Seq != 56 {
		t.Fatal(err, len(page))
	}
	publish(t, db, g.ID, 106)
	page, err = idx.Search(ctx, g.ID, json.RawMessage(`{"q":"联调","before":"56"}`))
	if err != nil || len(page) != 50 || page[0].Message.Seq != 55 || page[49].Message.Seq != 6 {
		t.Fatal(err, len(page))
	}
	page, err = idx.Search(ctx, g.ID, json.RawMessage(`{"before":6}`))
	if err != nil || len(page) != 5 || page[4].Message.Seq != 1 {
		t.Fatal(err, len(page))
	}
	counts, err := idx.Facets(ctx, g.ID, json.RawMessage(`{"q":"联调","before":"6"}`))
	if err != nil || counts.Total != 106 || len(counts.Senders) != 1 || counts.Senders[0].Count != 106 {
		t.Fatal(counts, err)
	}
	req := json.RawMessage(`{"id":"` + target + `"}`)
	around, err := idx.Locate(ctx, g.ID, req)
	if err != nil || len(around) != 21 || around[0].Seq != 50 || around[10].ID != target || around[20].Seq != 70 {
		t.Fatal(err, len(around))
	}
	if _, err := idx.Locate(ctx, "2222222222", req); !errors.Is(err, store.ErrMissing) {
		t.Fatal(err)
	}
	other, err := idx.Search(ctx, "2222222222", json.RawMessage(`{}`))
	if err != nil || len(other) != 1 || other[0].Message.GroupID != "2222222222" {
		t.Fatal(other, err)
	}
	if _, err := idx.Search(ctx, g.ID, json.RawMessage(`{"before":"-1"}`)); !errors.Is(err, store.ErrInvalid) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := idx.Search(canceled, g.ID, json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestSearchKnowledge(t *testing.T) {
	db, idx, g := searchStore(t)
	ctx := t.Context()
	m := publish(t, db, g.ID, 1)
	publish(t, db, g.ID, 2)
	filter := json.RawMessage(`{"project":"项目a","status":"已生效"}`)
	proposal, err := db.ReviewKnowledge(ctx, g.ID, "uid1", "甲", json.RawMessage(`{"action":"propose","title":"标题","text":"正文","sourceIds":["`+m.ID+`"],"projects":"项目A"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := idx.Search(ctx, g.ID, filter); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	_, err = db.ReviewKnowledge(ctx, g.ID, "uid1", "甲", json.RawMessage(`{"action":"approve","id":"`+proposal.(store.KnowledgeItem).ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := idx.Search(ctx, g.ID, filter); err != nil || len(got) != 1 || got[0].Message.ID != m.ID {
		t.Fatal(got, err)
	}
}
