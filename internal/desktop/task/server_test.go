package task

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"tongpin.local/lan/internal/desktop/wake"
	"tongpin.local/lan/internal/server/archive"
	serverfiles "tongpin.local/lan/internal/server/files"
	"tongpin.local/lan/internal/server/store"
)

// Exercise the real server encoders and chunk service in an isolated store.
// The authenticated transport injects asBot and version before dispatch.
func TestServerContextAndAttachments(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g, err := db.CreateGroup(ctx, "任务联调", "owner", "甲")
	if err != nil {
		t.Fatal(err)
	}
	send := func(body, quote string, files ...store.Attachment) store.Message {
		t.Helper()
		in := store.Input{Sender: store.Sender{GroupID: g.ID, MemberID: g.OwnerID, Role: "human"}, RequestID: rand.Text(), From: "甲", Text: body, ReplyTo: quote, Files: files}
		if quote != "" {
			in.Assistants = json.RawMessage(`[{"uid":"private-assistant","name":"助手","role":"bot","by":"甲","project":"数据处理"}]`)
		}
		m, err := db.Send(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	body := append(bytes.Repeat([]byte("A"), chunk), []byte("原始资料")...)
	send("接口第一版", "", store.Attachment{ID: firstID, Name: "接口.md", Data: body})
	quote := send("请查阅接口文档", "", store.Attachment{ID: "cccccccccccccccccccccc", Name: "引用.txt", Data: []byte("引用正文")})
	source := send("@助手 请读接口.md", quote.ID)
	send("接口第二版", "", store.Attachment{ID: secondID, Name: "接口.md", Data: []byte("后来的资料")})
	raw, err := json.Marshal(archive.Compact(source))
	if err != nil {
		t.Fatal(err)
	}
	var q wake.Message
	if err = json.Unmarshal(raw, &q); err != nil {
		t.Fatal(err)
	}
	manager := serverfiles.New(db)
	uploader := store.UploadOwner(g.OwnerID, "synthetic-version")
	var recovering bool
	var reserved []string
	call := func(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		var result any
		var err error
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		fields["asBot"], fields["version"] = true, "synthetic-version"
		raw, err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		switch op {
		case "context.get":
			var req struct{ ID string }
			if json.Unmarshal(raw, &req) != nil || req.ID != source.ID {
				t.Fatal("wrong question")
			}
			result, err = archive.Context(ctx, db, g.ID, req.ID)
		case "fileGet":
			result, err = manager.Call(ctx, g.ID, g.OwnerID, op, raw)
		case "fileStart", "filePut", "fileDrop":
			if recovering && op == "filePut" && len(reserved) == 2 {
				return nil, errors.New("transport stopped")
			}
			result, err = manager.Call(ctx, g.ID, uploader, op, raw)
			if recovering && op == "fileStart" && err == nil {
				reserved = append(reserved, result.(map[string]string)["id"])
			}
		default:
			t.Fatal("unexpected operation", op)
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	}
	task, err := Prepare(ctx, t.TempDir(), "助手", []wake.Message{q}, call)
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	if task.Dir != "" {
		t.Fatal("eager group file download")
	}
	for _, id := range []string{"cccccccccccccccccccccc", firstID} {
		tool(t, task, []wake.Message{q}, downloadAttachment, map[string]string{"attachmentId": id})
	}
	if string(readLocal(t, task.Dir, "input-1.txt")) != "引用正文" || !bytes.Equal(readLocal(t, task.Dir, "input-2.md"), body) {
		t.Fatal("wrong version in handoff")
	}
	history := []byte(task.Prompt)
	if !bytes.Contains(history, []byte(quote.Text)) || !bytes.Contains(history, []byte("数据处理")) || bytes.Contains(history, []byte("第二版")) || bytes.Contains(history, []byte("private-assistant")) {
		t.Fatal("unexpected context")
	}
	writeLocal(t, task.Dir, "答复.md", body)
	ids, err := attachAndUpload(ctx, task, "答复.md")
	if err != nil || len(ids) != 1 {
		t.Fatal("server rejected output", err)
	}
	outputs, err := manager.Resolve(ctx, g.ID, uploader, ids)
	if err != nil || len(outputs) != 1 || outputs[0].Name != "答复.md" || !bytes.Equal(outputs[0].Data, body) {
		t.Fatal("output bytes changed", err)
	}
	Drop(ctx, call, ids)
	if _, err = manager.Resolve(ctx, g.ID, uploader, ids); err == nil {
		t.Fatal("dropped upload still available")
	}
	recovering = true
	writeLocal(t, task.Dir, "附件甲.txt", []byte("甲"))
	writeLocal(t, task.Dir, "附件乙.txt", []byte("乙"))
	ids, err = attachAndUpload(ctx, task, "附件甲.txt", "附件乙.txt")
	if err == nil || len(ids) != 0 || len(reserved) != 2 {
		t.Fatal("partial upload returned to caller")
	}
	for _, id := range reserved {
		if _, err = manager.Resolve(ctx, g.ID, uploader, []string{id}); err == nil {
			t.Fatal("aborted upload still available")
		}
	}
	if err = task.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(task.Dir); !os.IsNotExist(err) {
		t.Fatal("task directory retained")
	}
}
