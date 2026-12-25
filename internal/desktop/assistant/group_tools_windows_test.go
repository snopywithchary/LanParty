package assistant

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/profile"
	desktopstore "tongpin.local/lan/internal/desktop/store"
	"tongpin.local/lan/internal/desktop/task"
	"tongpin.local/lan/internal/desktop/wake"
	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server"
	"tongpin.local/lan/internal/server/store"
)

// Only the model is scripted. Use the actual authenticated transport, group
// archive, upload reservations, final reply and protected local checkpoints.
func TestGroupToolRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	group, err := store.Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer group.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	assets := fstest.MapFS{}
	for _, name := range []string{"index.html", "diagram.html", "client.js", "diagram.js", "mark.svg", "style.css"} {
		assets[name] = &fstest.MapFile{}
	}
	api, err := server.New(group, listener.Addr().String(), assets)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- api.Serve(ctx, listener) }()
	defer func() {
		cancel()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	origin := "http://" + listener.Addr().String()
	host, _, err := client.Create(ctx, origin, "甲", "工具回环")
	if err != nil {
		t.Fatal(err)
	}
	ident := host.Identity()
	guest, _, err := client.Join(ctx, origin, ident.RoomID, "乙", nil)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := client.MemberID(ident.Secret)
	guestID, _ := client.MemberID(guest.Identity().Secret)
	account := profile.Account{Key: "tools", RoomID: ident.RoomID, ServerID: ident.ServerID, Secret: ident.Secret, MemberID: uid, Name: "甲"}
	cfg := binding.Config{ID: protocol.NewAssistantID(), Version: rand.Text(), Name: "组内助手", Root: t.TempDir(), Thread: thread, Mode: "managed", Managed: true, AllMembers: true}
	members := []wake.Member{{Name: "甲", Role: "human", UID: uid, Owner: true}, {Name: "乙", Role: "human", UID: guestID}, {Name: cfg.Name, UID: protocol.AssistantUID(uid, cfg.ID), By: "甲", Role: "bot"}}
	local := t.TempDir()
	open := func(initial bool) (*Controller, *desktopstore.DB, *desktopstore.Slot) {
		t.Helper()
		db, e := desktopstore.Open(local)
		if e != nil {
			t.Fatal(e)
		}
		slot := db.Slot(account, cfg.ID)
		if initial {
			if e = slot.Save(account, binding.State{Config: &cfg}); e != nil {
				t.Fatal(e)
			}
		}
		c := New(ctx, slot, account, Hooks{ID: cfg.ID, Members: func() []wake.Member { return members }, Changed: func(Status, bool) {}})
		if e = c.load(); e != nil {
			t.Fatal(e)
		}
		c.Online(host)
		return c, db, slot
	}
	c, db, slot := open(true)
	defer func() { c.stop(false); c.Offline(); db.Close() }()
	var lastSent time.Time
	var future string
	send := func(text, reply string, files []string) wake.Message {
		t.Helper()
		// The same human participant must respect the server's 180ms send limit.
		if delay := 200*time.Millisecond - time.Since(lastSent); delay > 0 {
			time.Sleep(delay)
		}
		data, e := guest.Call(ctx, "send", encode(map[string]any{"requestId": rand.Text(), "text": text, "replyTo": reply, "files": files}))
		var msg wake.Message
		if e != nil || json.Unmarshal(data, &msg) != nil || msg.ID == "" {
			t.Fatal("send question", e)
		}
		lastSent = time.Now()
		return msg
	}
	var current wake.Message
	var r *run
	var answer string
	n := 0
	model := modelFunc(func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
		n++
		if o.Previous != nil || o.Tool == nil || !strings.Contains(prompt, "早期说明") || strings.Contains(prompt, future) || !strings.Contains(prompt, current.Files[0].ID) {
			t.Fatal("wrong inline context")
		}
		if entries, e := os.ReadDir(cfg.Root); e != nil || len(entries) != 0 {
			t.Fatal("eager task files")
		}
		ref := codex.TurnRef{ThreadID: id, ClientID: rand.Text(), TurnID: rand.Text(), StartedAt: time.Now()}
		if e := o.Save(ref); e != nil {
			t.Fatal("save", e)
		}
		invoke := func(name string, params map[string]any, expected string) {
			t.Helper()
			got, e := o.Tool(ctx, name, encode(params))
			if e != nil || !strings.Contains(got.Text, expected) || strings.Contains(got.Text, future) {
				t.Fatalf("%s: %v, missing %s", name, e, expected)
			}
		}
		invoke("get_group_messages", map[string]any{"limit": 1}, "早期说明")
		invoke("search_group_history", map[string]any{"query": "早期说明"}, "早期说明")
		invoke("get_discussion", map[string]any{}, current.Text)
		invoke("list_attachments", map[string]any{"messageId": current.ID}, "说明.txt")
		params := map[string]any{"attachmentId": current.Files[0].ID}
		invoke("read_attachment", params, "附件原文")
		invoke("download_attachment", params, "input-1.txt")
		invoke("attach_file", map[string]any{"path": "结果.md", "text": "已核对的附件"}, "结果.md")
		if !o.HasAttachments() {
			t.Fatal("no pending attachment")
		}
		if data, e := slot.Attachment(current.ID, outputID(0)); e != nil || string(data) != "已核对的附件" {
			t.Fatal("missing durable bytes", e)
		}
		if answer == "" {
			r.online.Store(nil)
		}
		return codex.Answer{TurnID: ref.TurnID, Text: answer, AttachmentsOnly: answer == ""}, nil
	})
	r = runModel(t, c, cfg, model)
	for _, body := range []string{"正文与附件", ""} {
		answer = body
		quote := send("早期说明", "", nil)
		uploaded, e := task.Share(ctx, guest.Call, "", []task.Attachment{{Name: "说明.txt", Data: []byte("附件原文")}})
		if e != nil {
			t.Fatal(e)
		}
		current = send("@组内助手 请查阅资料", quote.ID, uploaded)
		future = "此后消息" + rand.Text()
		send(future, current.ID, nil)
		if !cfg.GroupTools {
			// Simulate a restart with a question addressed before the upgrade.
			// Both the server and the durable queue must recognize it afterwards.
			if err = slot.SaveQueue([]wake.Message{current}, true, nil); err != nil {
				t.Fatal("stage old queue", err)
			}
			c.stop(false)
			c.Offline()
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			c, db, slot = open(false)
			oldVersion := cfg.Version
			cfg = *c.saved.Config
			if err = c.restoreSession(ctx, prepared(func(_ context.Context, mode, source, _ string) (string, error) {
				if mode != "new" || source != "" {
					t.Fatal("unexpected source")
				}
				return original, nil
			}), &cfg); err != nil || !cfg.GroupTools || cfg.Version != oldVersion || cfg.Thread == thread {
				t.Fatal("could not preserve the original registration", err)
			}
			queued, paused, e := slot.LoadQueue()
			if e != nil || !paused || len(queued) != 1 || queued[0].ID != current.ID {
				t.Fatal("lost previous queue during automatic session replacement", e)
			}
			r = runModel(t, c, cfg, model)
			r.recovering.Wait()
			if e = r.queue.Pause(false); e != nil {
				t.Fatal(e)
			}
			r.queue.Wait()
			if r.lastErr != nil {
				t.Fatal("queued reply", r.lastErr)
			}
		} else if err = r.reply(ctx, []wake.Message{current}, nil); err != nil {
			t.Fatal("reply", err)
		}
		if entries, e := os.ReadDir(cfg.Root); e != nil || len(entries) != 0 {
			t.Fatal("task files not cleaned")
		}
		if body == "" {
			st, e := slot.Load(account)
			if e != nil || len(st.Pending) != 1 || !st.Pending[0].Ready || len(st.Pending[0].Outputs) != 1 || st.Pending[0].Attempted {
				t.Fatal("lost attachment-only pending reply", e)
			}
			c.stop(false)
			c.Offline()
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			c, db, slot = open(false)
			r = runModel(t, c, cfg, model)
			r.recovering.Wait()
			if r.lastErr != nil {
				t.Fatal("database recovery", r.lastErr)
			}
		}
		raw, e := guest.Call(ctx, "poll", encode(map[string]any{}))
		var page struct{ Messages []wake.Message }
		if e != nil || json.Unmarshal(raw, &page) != nil {
			t.Fatal("verify", e)
		}
		count := 0
		for _, m := range page.Messages {
			if m.Role != "bot" || m.ReplyTo != current.ID {
				continue
			}
			count++
			if m.Text != body || len(m.Files) != 1 || m.Files[0].Name != "结果.md" {
				t.Fatal("split or incorrect post")
			}
			raw, e = guest.Call(ctx, "fileGet", encode(map[string]any{"id": m.Files[0].ID, "index": 0}))
			var part struct{ Data string }
			if e != nil || json.Unmarshal(raw, &part) != nil {
				t.Fatal("download published attachment", e)
			}
			data, e := base64.RawURLEncoding.DecodeString(part.Data)
			if e != nil || !bytes.Equal(data, []byte("已核对的附件")) {
				t.Fatal("wrong published bytes")
			}
		}
		if count != 1 || len(r.pending) != 0 {
			t.Fatal("missing or duplicate post", count, len(r.pending))
		}
		if _, e = slot.Attachment(current.ID, outputID(0)); e == nil {
			t.Fatal("snapshot retained after receipt")
		}
	}
	if n != 2 {
		t.Fatal("recovery resubmitted model input", n)
	}
}

func TestFailedAttachBlocksEntireReply(t *testing.T) {
	c, peer, cfg := setup(t)
	r := runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
		ref := codex.TurnRef{ClientID: "client-test", ThreadID: id, TurnID: "verified", StartedAt: time.Now()}
		if err := o.Save(ref); err != nil {
			t.Fatal(err)
		}
		if _, err := o.Tool(ctx, "attach_file", json.RawMessage(`{"path":"../not-allowed.txt"}`)); err == nil {
			t.Fatal("unsafe file accepted")
		}
		if len(peer.store.state.Pending) != 1 || !peer.store.state.Pending[0].OutputFailed {
			t.Fatal("refusal not durable")
		}
		return codex.Answer{TurnID: ref.TurnID, Text: "SAFE"}, nil
	})
	if err := r.reply(t.Context(), []wake.Message{question(5)}, nil); err == nil || peer.sends != 0 || len(r.pending) != 0 {
		t.Fatal("partial publication", err)
	}
}

func TestToolAccessRevocationAndPrivateTurn(t *testing.T) {
	c, peer, cfg := setup(t)
	var r *run
	var local bool
	r = runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
		ref := codex.TurnRef{ClientID: rand.Text(), ThreadID: id, TurnID: rand.Text(), StartedAt: time.Now()}
		if err := o.Save(ref); err != nil {
			t.Fatal(err)
		}
		if local {
			if o.Tool != nil || o.HasAttachments != nil {
				t.Fatal("group tools enabled on a local turn")
			}
			return codex.Answer{TurnID: ref.TurnID, Text: "private"}, nil
		}
		if o.Tool == nil {
			t.Fatal("missing group tools")
		}
		r.revoking.Store(true)
		if _, err := o.Tool(ctx, "list_attachments", json.RawMessage(`{"messageId":"q5"}`)); err == nil {
			t.Fatal("revoked turn retained a tool")
		}
		return codex.Answer{}, codex.ErrInterrupted
	})
	local = true
	if e := r.reply(t.Context(), []wake.Message{{ID: "local-case", Role: "local", Text: "私聊"}}, nil); e != nil {
		t.Fatal(e)
	}
	local = false
	if e := r.reply(t.Context(), []wake.Message{question(5)}, nil); e == nil || peer.sends != 0 {
		t.Fatal("revoked reply published", e)
	}
}
