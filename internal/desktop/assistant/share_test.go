package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/share"
	"tongpin.local/lan/internal/desktop/task"
	"tongpin.local/lan/internal/desktop/wake"
)

type sharePeer struct {
	*service
	count   int
	unknown bool
	ack     json.RawMessage
	drop    bool
	busy    bool
}

func (p *sharePeer) Call(ctx context.Context, op string, data json.RawMessage) (json.RawMessage, error) {
	if op != "poll" {
		return nil, invalid
	}
	return encode(map[string]any{"roomId": "1234567890", "uid": owner, "title": "开发群", "bot": "小助", "members": []wake.Member{{Role: "bot", Name: "小助", By: "组长", UID: owner + "-bot"}, {Role: "bot", Name: "乙助手", By: "小乙", UID: sender + "-bot"}}}), nil
}
func (p *sharePeer) Assistant(ctx context.Context, version, action string, data json.RawMessage) (json.RawMessage, error) {
	if version != "version-of-this-bot" {
		return nil, invalid
	}
	switch action {
	case "bot.busy":
		var status struct{ Busy bool }
		if err := json.Unmarshal(data, &status); err != nil {
			return nil, err
		}
		p.busy = status.Busy
		return encode(true), nil
	case "send":
		var req struct {
			Proactive                bool
			Text, ReplyTo, RequestID string
			Targets                  []struct{ Name, UID string }
		}
		if err := json.Unmarshal(data, &req); err != nil {
			return nil, err
		}
		if !req.Proactive {
			return p.service.Assistant(ctx, version, action, data)
		}
		if p.busy {
			return nil, errors.New("server rejects proactive posts while bot.busy")
		}
		if req.ReplyTo != "" || !strings.HasPrefix(req.RequestID, "share-") {
			p.t.Fatal("not an independent post")
		}
		if strings.Contains(req.Text, "核对") && (req.Text != "@乙助手 核对" || len(req.Targets) != 1 || req.Targets[0].UID != sender+"-bot") {
			p.t.Fatal("not pinned")
		}
		p.count++
		if p.unknown {
			return nil, &client.Error{Code: "unknown", Message: "结果未知"}
		}
		p.ack = encode(wake.Message{ID: "posted", Role: "bot", UID: owner + "-bot", RequestID: req.RequestID, From: "小助", Text: req.Text})
		return p.ack, nil
	case "receipt":
		var req struct{ RequestID string }
		var ack wake.Message
		if json.Unmarshal(data, &req) != nil || json.Unmarshal(p.ack, &ack) != nil || ack.RequestID != req.RequestID {
			return encode(nil), nil
		}
		return p.ack, nil
	case "fileStart":
		return encode(map[string]string{"id": strings.Repeat("f", 22)}), nil
	case "filePut":
		return nil, errors.New("upload failed")
	case "fileDrop":
		p.drop = true
		return encode(true), nil
	}
	return p.service.Assistant(ctx, version, action, data)
}

func TestShareDuringLocalAndGroupTurns(t *testing.T) {
	c, p, cfg := setup(t)
	c.account.RoomID = "1234567890"
	peer := &sharePeer{service: p}
	c.Online(peer)
	started, finish := make(chan struct{}), make(chan struct{})
	r := runModel(t, c, cfg, func(ctx context.Context, id, text string, o codex.Options) (codex.Answer, error) {
		ref := codex.TurnRef{ThreadID: id, ClientID: "client", TurnID: "turn", StartedAt: time.Now()}
		if err := o.Save(ref); err != nil {
			return codex.Answer{}, err
		}
		select {
		case started <- struct{}{}:
		case <-ctx.Done():
			return codex.Answer{}, ctx.Err()
		}
		select {
		case <-finish:
			return codex.Answer{TurnID: ref.TurnID, Text: "SAFE"}, nil
		case <-ctx.Done():
			return codex.Answer{}, ctx.Err()
		}
	})
	defer r.cancel()
	req := share.Request{Op: "send", CWD: cfg.Root, Thread: thread, Scope: r.shares.current(), Text: "进度"}
	for _, local := range []bool{true, false, true} {
		if local {
			if _, err := c.Execute("local", encode(map[string]string{"text": "本机任务"})); err != nil {
				t.Fatal(err)
			}
		} else {
			c.Accept(question(5))
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("turn did not start")
		}
		if c.snapshot().State != "busy" || !r.queue.Busy() || peer.busy == local {
			t.Errorf("local=%t, desktop=%s, public busy=%t", local, c.snapshot().State, peer.busy)
		}
		got, err := c.Share(t.Context(), req, nil)
		if local {
			if err != nil || got.(map[string]any)["sent"] != true {
				t.Errorf("local post: %v %v", got, err)
			}
			withFile := req
			withFile.Count = 1
			_, err = c.Share(t.Context(), withFile, func(context.Context) ([]task.Attachment, error) {
				if _, dup := c.Share(t.Context(), req, nil); !errors.Is(dup, shareBusy) {
					t.Errorf("concurrent post: %v", dup)
				}
				return nil, shareCancelled
			})
			if !errors.Is(err, shareCancelled) {
				t.Errorf("attachment read: %v", err)
			}
		} else if !errors.Is(err, shareBusy) {
			t.Errorf("group post: %v", err)
		}
		finish <- struct{}{}
		r.queue.Wait()
	}
	if peer.count != 2 || p.sends != 1 {
		t.Fatalf("proactive posts=%d automatic replies=%d", peer.count, p.sends)
	}
}

func TestShareStaysWithOriginalBinding(t *testing.T) {
	c, p, cfg := setup(t)
	c.account.RoomID = "1234567890"
	peer := &sharePeer{service: p}
	c.Online(peer)
	r := runModel(t, c, cfg, func(context.Context, string, string, codex.Options) (codex.Answer, error) { panic("unexpected turn") })
	call := func(req share.Request, read share.ReadFiles, want string) map[string]any {
		t.Helper()
		if req.CWD == "" {
			req.CWD = cfg.Root
		}
		if req.Thread == "" {
			req.Thread = thread
		}
		value, err := c.Share(t.Context(), req, read)
		if want != "" {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s expected %s, got %v", req.Op, want, err)
			}
			return nil
		}
		if err != nil {
			t.Fatal(req.Op, err)
		}
		return value.(map[string]any)
	}
	call(share.Request{Op: "list", CWD: t.TempDir()}, nil, "工作目录")
	call(share.Request{Op: "list", Thread: original}, nil, "绑定")
	scope := call(share.Request{Op: "list"}, nil, "")["scope"].(string)
	plan := func() string { return call(share.Request{Op: "plan", Scope: scope}, nil, "")["task"].(string) }
	call(share.Request{Op: "send", Scope: "stale", Text: "不发"}, nil, "变更")
	first := plan()
	done := share.Request{Op: "send", Task: first, Text: "核对", To: []string{"小乙"}}
	if call(done, nil, "")["sent"] != true {
		t.Fatal("not acknowledged")
	}
	call(done, nil, "已结束")
	cancel := plan()
	call(share.Request{Op: "send", Task: cancel, Count: 1}, func(context.Context) ([]task.Attachment, error) {
		call(share.Request{Op: "cancel", Task: cancel}, nil, "")
		return []task.Attachment{{Name: "result.txt", Data: []byte("cancel")}}, nil
	}, "取消")
	call(share.Request{Op: "send", Task: cancel, Text: "不补发"}, nil, "已结束")
	broken := plan()
	call(share.Request{Op: "send", Task: broken, Count: 1}, func(context.Context) ([]task.Attachment, error) {
		return []task.Attachment{{Name: "result.pdf", Data: []byte("upload failed")}}, nil
	}, "upload failed")
	if !peer.drop {
		t.Fatal("temporary file survived failure")
	}
	call(share.Request{Op: "send", Task: broken, Failure: "不得补发"}, nil, "已结束")
	busy := plan()
	r.work.Lock()
	call(share.Request{Op: "send", Task: busy, Text: "禁止重复发帖"}, nil, "正在处理")
	r.work.Unlock()
	call(share.Request{Op: "send", Task: busy, Text: "重试"}, nil, "已结束")
	uncertain := plan()
	peer.unknown = true
	call(share.Request{Op: "send", Task: uncertain, Failure: "编译失败"}, nil, "待核对")
	call(share.Request{Op: "send", Task: uncertain, Text: "重试"}, nil, "已结束")
	if peer.count != 2 {
		t.Fatalf("send count %d", peer.count)
	}
	lost := plan()
	c.Offline()
	c.Online(peer)
	c.refresh()
	r.recovering.Wait()
	call(share.Request{Op: "send", Task: lost, Text: "离线时的旧任务"}, nil, "已结束")
	call(share.Request{Op: "send", Scope: scope, Text: "断线前的授权"}, nil, "变更")
	scope = call(share.Request{Op: "list"}, nil, "")["scope"].(string)
	stale := plan()
	c.stop(false)
	runModel(t, c, cfg, nil)
	call(share.Request{Op: "send", Task: stale, Text: "切换后"}, nil, "已结束")
	call(share.Request{Op: "send", Scope: scope, Text: "恢复后"}, nil, "变更")
}
