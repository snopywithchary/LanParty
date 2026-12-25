package task

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tongpin.local/lan/internal/desktop/wake"
)

func TestAttachmentToolsLazyAndScoped(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	m := question()
	image, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRfkAAAAASUVORK5CYII=")
	pdf := []byte("%PDF-1.7\nfixture")
	text := []byte(strings.Repeat("字", 4095) + "😀末尾")
	const third = "cccccccccccccccccccccc"
	m.Files = []wake.File{
		{ID: firstID, Name: "../图.png", Type: "image/png", Size: int64(len(image))},
		{ID: secondID, Name: "文档.pdf", Type: "application/pdf", Size: int64(len(pdf))},
		{ID: third, Name: "内容.txt", Type: "text/plain", Size: int64(len(text))},
	}
	reads := map[string]int{}
	task, err := Prepare(ctx, dir, "助手", []wake.Message{m}, func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		if op == "context.get" {
			return json.RawMessage(`{"messages":[]}`), nil
		}
		var p struct {
			ID    string
			Index int
		}
		if op != "fileGet" || json.Unmarshal(raw, &p) != nil || p.Index != 0 {
			t.Fatal("unexpected tool I/O", op)
		}
		data := map[string][]byte{firstID: image, secondID: pdf, third: text}[p.ID]
		if data == nil {
			t.Fatal("unknown attachment")
		}
		reads[p.ID]++
		return json.Marshal(map[string]string{"data": encoding.EncodeToString(data)})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	batch := []wake.Message{m}
	meta := tool(t, task, batch, listAttachments, map[string]string{"messageId": m.ID})
	for _, expected := range []string{firstID, secondID, "图.png", "image/png", fmt.Sprintf(`"size":%d`, len(pdf))} {
		if !strings.Contains(meta.Text, expected) || !strings.Contains(task.Prompt, strings.Replace(expected, `"size":`, "", 1)) {
			t.Fatal("missing metadata", expected)
		}
	}
	if strings.Contains(meta.Text, "../") || len(reads) > 0 || task.Dir != "" {
		t.Fatal("eager or unsafe attachment handling")
	}
	img := tool(t, task, batch, readAttachment, map[string]string{"attachmentId": firstID})
	if img.ImageURL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(image) || img.Text != "" {
		t.Fatal("image not returned as native image")
	}
	for _, offset := range []int{0, 4096} {
		v := tool(t, task, batch, readAttachment, map[string]any{"attachmentId": third, "offset": offset})
		var out struct {
			Text       string
			NextOffset int
		}
		if json.Unmarshal([]byte(v.Text), &out) != nil || offset == 0 && (out.NextOffset != 4096 || !strings.HasSuffix(out.Text, "😀")) || offset == 4096 && out.Text != "末尾" {
			t.Fatal("broken Unicode page")
		}
	}
	p := map[string]string{"attachmentId": secondID}
	if !strings.Contains(tool(t, task, batch, readAttachment, p).Text, downloadAttachment) {
		t.Fatal("binary exposed as text")
	}
	if entries, e := os.ReadDir(dir); e != nil || len(entries) != 0 {
		t.Fatal("inline content on disk")
	}
	a := tool(t, task, batch, downloadAttachment, p)
	b := tool(t, task, batch, downloadAttachment, p)
	if a.Text != b.Text || !bytes.Equal(readLocal(t, task.Dir, "input-1.pdf"), pdf) || reads[firstID] != 1 || reads[secondID] != 1 || reads[third] != 1 {
		t.Fatal("duplicate transfer", reads)
	}
	if e := task.Close(); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(task.Dir); !os.IsNotExist(e) {
		t.Fatal("directory left behind")
	}
	if _, e := task.Tool(ctx, batch, listAttachments, json.RawMessage(`{"messageId":"question"}`), nil); e == nil {
		t.Fatal("used expired context")
	}
}

func TestListAttachmentsForCitedMessage(t *testing.T) {
	ctx := t.Context()
	batch := []wake.Message{question()}
	requests := 0
	task, err := Prepare(ctx, t.TempDir(), "助手", batch, func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		if op == "context.get" {
			return json.RawMessage(`{"messages":[],"reference":{"discussion":[{"id":"early"}],"evidence":[{"id":"hidden"}],"knowledge":[{"title":"接口","sources":["future","misdirected"]}]}}`), nil
		}
		var p struct {
			Quote, Before string
			Limit         int
		}
		if op != "poll" || json.Unmarshal(raw, &p) != nil || p.Before != "121" || p.Limit != 1 {
			t.Fatal("unexpected metadata lookup", op, string(raw))
		}
		requests++
		q := wake.Message{ID: "early", Cursor: "9", Files: []wake.File{{ID: firstID, Name: "原文.pdf", Size: 12}}}
		if p.Quote == "future" {
			q.ID, q.Cursor = "future", "122"
		}
		return json.Marshal(history{Quote: &q})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	if requests != 0 {
		t.Fatal("prefetched excerpts")
	}
	for _, id := range []string{"unlisted", "hidden", "future", "misdirected"} {
		args, _ := json.Marshal(map[string]string{"messageId": id})
		if _, err := task.Tool(ctx, batch, listAttachments, args, nil); err == nil {
			t.Fatal("accepted attachment outside visible reference", id)
		}
	}
	for range 2 {
		out := tool(t, task, batch, listAttachments, map[string]string{"messageId": "early"})
		if !strings.Contains(out.Text, "原文.pdf") {
			t.Fatal("missing metadata")
		}
	}
	if requests != 3 || task.Dir != "" {
		t.Fatal("unexpected I/O", requests)
	}
}

func TestAttachFileSnapshotAndLimits(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	task, err := Prepare(ctx, dir, "助手", []wake.Message{question()}, func(_ context.Context, op string, _ json.RawMessage) (json.RawMessage, error) {
		if op != "context.get" {
			t.Fatal("premature upload", op)
		}
		return json.RawMessage(`{"messages":[]}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	var files []Attachment
	call := func(args string) error {
		_, e := task.Tool(ctx, []wake.Message{question()}, attachFile, json.RawMessage(args), func(f Attachment) error { files = append(files, f); return nil })
		return e
	}
	for _, args := range []string{`{}`, `{"path":"../report.md"}`, `{"path":"input-3.md","text":"x"}`, `{"path":"token.txt","text":"password=long-synthetic-test"}`, `{"path":"link","prepare":true}`, `{"path":"report.md","room":"other"}`} {
		if e := call(args); e == nil {
			t.Fatal("unsafe output", args)
		}
	}
	if len(files) != 0 || task.Dir != "" {
		t.Fatal("invalid requests changed task")
	}
	for i := 0; i < 2; i++ {
		if err = call(`{"path":"inline.md","text":"正文"}`); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) != 1 || string(files[0].Data) != "正文" || task.Dir != "" {
		t.Fatal("inline file not deduplicated")
	}
	if err = call(`{"prepare":true}`); err != nil {
		t.Fatal(err)
	}
	writeLocal(t, task.Dir, "reply.md", []byte("final"))
	raw, _ := json.Marshal(map[string]string{"path": filepath.Base(task.Dir) + "/reply.md"})
	if err = call(string(raw)); err != nil {
		t.Fatal(err)
	}
	writeLocal(t, task.Dir, "reply.md", []byte("replacement"))
	if len(files) != 2 || string(files[1].Data) != "final" {
		t.Fatal("not a snapshot")
	}
	for i := 2; i < 6; i++ {
		if err = call(fmt.Sprintf(`{"path":"%d.txt","text":"file"}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	if call(`{"path":"extra.txt","text":"no"}`) == nil || len(files) != maxFiles {
		t.Fatal("limit bypass")
	}
	_ = task.Close()
	if string(readLocal(t, task.Dir, "reply.md")) != "replacement" {
		t.Fatal("cleaned replaced file")
	}
}

func TestGroupInsertionAndToolFailures(t *testing.T) {
	m, other := question(), question()
	other.ID, other.Cursor = "second", "124"
	other.Files = []wake.File{{ID: secondID, Name: "B.txt", Size: 2}}
	ctx := t.Context()
	n := 0
	prepare := func(q wake.Message) *Task {
		x, e := Prepare(ctx, t.TempDir(), "助手", []wake.Message{q}, func(_ context.Context, op string, _ json.RawMessage) (json.RawMessage, error) {
			if op == "context.get" {
				return json.RawMessage(`{"messages":[]}`), nil
			}
			if op != "fileGet" {
				t.Fatal("unknown op", op)
			}
			n++
			if n == 1 {
				return json.RawMessage(`{"data":"YQ"}`), nil
			}
			return json.RawMessage(`{"data":"T0s"}`), nil
		})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = x.Close() })
		return x
	}
	first, second := prepare(m), prepare(other)
	batch := []wake.Message{m, other}
	args := json.RawMessage(`{"attachmentId":"bbbbbbbbbbbbbbbbbbbbbb"}`)
	if _, err := first.Tool(ctx, batch, readAttachment, args, nil); err == nil || n != 0 {
		t.Fatal("unsubmitted attachment readable")
	}
	first.Include(second)
	if _, err := first.Tool(ctx, batch, readAttachment, args, nil); err == nil {
		t.Fatal("corrupt file accepted")
	}
	if result, err := first.Tool(ctx, batch, readAttachment, args, nil); err != nil || !strings.Contains(result.Text, "OK") || n != 2 {
		t.Fatal("retry failed", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := first.Tool(cancelled, batch, readAttachment, args, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled operation reused data")
	}
	fail := errors.New("disk")
	save := func(Attachment) error { return fail }
	if _, err := first.Tool(ctx, batch, attachFile, json.RawMessage(`{"path":"out.txt","text":"x"}`), save); !errors.Is(err, fail) || len(first.outputs) > 0 {
		t.Fatal("acknowledged uncommitted file")
	}
	if _, err := first.Tool(ctx, []wake.Message{{Role: "local"}}, readAttachment, args, nil); err == nil {
		t.Fatal("local turn read group content")
	}
}
