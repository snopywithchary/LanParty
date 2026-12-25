package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"testing"
	"testing/fstest"
	"time"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/server"
	"tongpin.local/lan/internal/server/store"
)

func TestAssistantLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db, err := store.Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	assets := fstest.MapFS{}
	for _, name := range []string{"index.html", "diagram.html", "client.js", "diagram.js", "mark.svg", "style.css"} {
		assets[name] = &fstest.MapFile{}
	}
	srv, err := server.New(db, listener.Addr().String(), assets)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, listener) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	origin := "http://" + listener.Addr().String()
	a, _, err := client.Create(ctx, origin, "甲", "临时测试")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := client.Join(ctx, origin, a.Identity().RoomID, "乙", nil)
	if err != nil {
		t.Fatal(err)
	}
	const version = "version-A-0000000001"
	raw := func(v any) json.RawMessage {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	must := func(c *client.Client, ver, action string, d any) json.RawMessage {
		t.Helper()
		var v json.RawMessage
		var err error
		if ver != "" {
			v, err = c.Assistant(ctx, ver, action, raw(d))
		} else {
			v, err = c.Call(ctx, action, raw(d))
		}
		if err != nil {
			t.Fatal(action, err)
		}
		if bytes.Contains(v, []byte(version)) {
			t.Fatal("private binding version escaped")
		}
		return v
	}
	id := func(v json.RawMessage) string {
		t.Helper()
		var m struct{ ID string }
		if json.Unmarshal(v, &m) != nil || m.ID == "" {
			t.Fatal("missing ID")
		}
		return m.ID
	}
	bind := map[string]any{"name": "甲助手", "project": "采集端", "allMembers": true}
	must(a, version, "bot", bind)
	must(a, version, "bot.busy", map[string]any{"busy": true})
	question := must(b, "", "send", map[string]string{"text": "@甲助手 请说明", "requestId": "ask-0000000000001"})
	var q struct {
		Assistants []struct {
			Name, UID, Role, By, Project string
			Busy                         bool
		}
	}
	if json.Unmarshal(question, &q) != nil || len(q.Assistants) != 1 || !q.Assistants[0].Busy || q.Assistants[0].By != "甲" {
		t.Fatal("missing assistant snapshot")
	}
	qid := id(question)
	bind["project"] = "更新后的项目"
	if _, err := a.Assistant(ctx, version, "bot", raw(bind)); err == nil {
		t.Fatal("changed a live profile without a new version")
	}
	must(a, version, "bot.busy", map[string]any{"busy": false})
	contextPage := must(a, version, "context.get", map[string]string{"id": qid})
	if !bytes.Contains(contextPage, []byte("采集端")) || !bytes.Contains(contextPage, []byte(`"busy":true`)) {
		t.Fatal("context used current profile")
	}
	body := []byte("合成附件")
	start := map[string]any{"name": "test.txt", "size": len(body)}
	file := id(must(a, version, "fileStart", start))
	part := map[string]any{"id": file, "index": 0, "data": base64.RawURLEncoding.EncodeToString(body)}
	if _, err := a.Call(ctx, "filePut", raw(part)); err == nil {
		t.Fatal("human could write into bot upload")
	}
	must(a, version, "filePut", part)
	req := map[string]string{"requestId": "wake-" + qid}
	reply := map[string]any{"requestId": req["requestId"], "replyTo": qid, "questionIds": []string{qid}, "text": "合成回复", "files": []string{file}}
	if _, err := b.Assistant(ctx, version, "send", raw(reply)); err == nil {
		t.Fatal("another member could use this binding")
	}
	msg := must(a, version, "send", reply)
	var saved struct{ Role, UID, By, From, ReplyTo string }
	if json.Unmarshal(msg, &saved) != nil || saved.Role != "bot" || saved.UID != q.Assistants[0].UID || saved.From != "甲助手" || saved.By != "甲" || saved.ReplyTo != qid {
		t.Fatal("wrong author or reply")
	}
	if id(must(a, version, "send", reply)) != id(msg) || id(must(a, version, "receipt", req)) != id(msg) {
		t.Fatal("duplicate post")
	}
	human := must(a, "", "send", map[string]string{"requestId": req["requestId"], "text": "同编号真人消息"})
	if id(human) == id(msg) || id(must(a, "", "receipt", req)) != id(human) {
		t.Fatal("role collision")
	}
	if !bytes.Contains(must(b, "", "fileGet", map[string]any{"id": file, "index": 0}), []byte(part["data"].(string))) {
		t.Fatal("download failed")
	}
	staged := id(must(a, version, "fileStart", start))
	const nextVersion = "version-A-0000000002"
	must(a, nextVersion, "bot", bind)
	if receipt := must(a, nextVersion, "receipt", req); string(receipt) != "null" {
		t.Fatal("new binding read an old receipt")
	}
	if _, err = a.Assistant(ctx, version, "receipt", raw(req)); err == nil {
		t.Fatal("retired version could query")
	}
	if _, err = a.Assistant(ctx, nextVersion, "send", raw(reply)); err == nil {
		t.Fatal("new binding inherited a question")
	}
	if _, err = a.Assistant(ctx, nextVersion, "fileDrop", raw(map[string]string{"id": staged})); err == nil {
		t.Fatal("new binding inherited an upload")
	}
	if _, err = a.Assistant(ctx, version, "bot", raw(map[string]string{"name": ""})); err == nil {
		t.Fatal("stale unbind")
	}
	must(a, nextVersion, "bot", map[string]string{"name": ""})
	if _, err = a.Assistant(ctx, nextVersion, "send", raw(reply)); err == nil {
		t.Fatal("unbound post")
	}
}
