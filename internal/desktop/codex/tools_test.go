package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func groupRequest(thread, turn, name string) frame {
	params, _ := json.Marshal(object{"threadId": thread, "turnId": turn, "callId": "call1", "tool": name, "arguments": object{}})
	return frame{ID: json.RawMessage(`"rpc1"`), Method: "item/tool/call", Params: params}
}

func TestToolRequestScopeAndEarlyResponse(t *testing.T) {
	c := &connection{writes: make(chan outgoing, 4), done: make(chan struct{})}
	op := &operation{thread: "group", direct: true}
	rt := NewRuntime(Config{}, func(Event) { t.Error("tool treated as an approval") })
	rt.conn, rt.op = c, op
	if rt.receive(c, groupRequest("group", "turn", "attach_file")) {
		t.Fatal("no handler on a private or grouping turn")
	}
	calls := 0
	stop := op.serveTools(t.Context(), c, func(_ context.Context, name string, args json.RawMessage) (ToolResult, error) {
		calls++
		if name != "get_discussion" {
			return ToolResult{}, errors.New("sensitive detail")
		}
		return ToolResult{Text: `{"messages":[]}`}, nil
	})
	defer stop()
	if !rt.receive(c, groupRequest("group", "turn", "get_discussion")) || len(op.early) != 1 {
		t.Fatal("early callback not buffered")
	}
	if len(c.writes) > 0 {
		t.Fatal("answered before pinning")
	}
	Options{runtime: rt, op: op}.bind("turn")
	check := func(want bool) {
		t.Helper()
		select {
		case v := <-c.writes:
			v.ack <- nil
			buf, _ := json.Marshal(v.value)
			var reply struct {
				ID     string
				Result struct {
					Success      bool
					ContentItems []struct{ Type, Text string }
				}
			}
			if json.Unmarshal(buf, &reply) != nil || reply.ID != "rpc1" || reply.Result.Success != want || len(reply.Result.ContentItems) != 1 || reply.Result.ContentItems[0].Type != "inputText" || strings.Contains(string(buf), "sensitive detail") {
				t.Fatal("bad tool result", string(buf))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing reply")
		}
	}
	check(true)
	for _, f := range []frame{groupRequest("other", "turn", "get_discussion"), groupRequest("group", "other", "get_discussion"), groupRequest("group", "", "get_discussion")} {
		if rt.receive(c, f) {
			t.Fatal("foreign turn handled")
		}
	}
	if rt.receive(&connection{}, groupRequest("group", "turn", "get_discussion")) {
		t.Fatal("other connection accepted")
	}
	if !rt.receive(c, groupRequest("group", "turn", "unknown")) {
		t.Fatal("missing error result")
	}
	check(false)
	op.direct = false
	if rt.receive(c, groupRequest("group", "turn", "get_discussion")) {
		t.Fatal("external turn accepted")
	}
	if calls != 2 {
		t.Fatal("unexpected tool count", calls)
	}
}

func TestToolCancellationWhileReading(t *testing.T) {
	c := &connection{writes: make(chan outgoing, 1), done: make(chan struct{})}
	op := &operation{thread: "group", turn: "turn", direct: true}
	rt := NewRuntime(Config{}, nil)
	rt.conn, rt.op = c, op
	started := make(chan struct{})
	stop := op.serveTools(t.Context(), c, func(ctx context.Context, _ string, _ json.RawMessage) (ToolResult, error) {
		close(started)
		<-ctx.Done()
		return ToolResult{}, ctx.Err()
	})
	if !rt.receive(c, groupRequest("group", "turn", "get_discussion")) {
		t.Fatal("tool not dispatched")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker blocked")
	}
	if rt.DirectTurn() != "turn" {
		t.Fatal("controls blocked by reader")
	}
	stop()
	if len(c.writes) > 0 {
		t.Fatal("late response after cleanup")
	}
}

func TestAttachmentOnlyTurnRequiresVerifiedSnapshot(t *testing.T) {
	ref := TurnRef{ThreadID: "thread-a", ClientID: "client-a", TurnID: "turn-a"}
	for _, body := range []string{strings.Replace(completed, final, `{"type":"dynamicToolCall"}`, 1), strings.Replace(completed, "公开回复", "", 1)} {
		if _, err := readTurn(t.Context(), ref, replay(t, page(body)), func() bool { return false }); !errors.Is(err, ErrFinal) {
			t.Fatal("empty reply without attachment accepted")
		}
		got, err := readTurn(t.Context(), ref, replay(t, page(body)), func() bool { return true })
		if err != nil || got.TurnID != "turn-a" || !got.AttachmentsOnly || got.Text != "" {
			t.Fatal("file-only reply lost", err, got)
		}
	}
	for _, bad := range []string{strings.Replace(completed, final, final+","+final, 1), strings.Replace(completed, "completed", "failed", 1), strings.Replace(completed, input, input+","+input, 1)} {
		if _, err := readTurn(t.Context(), ref, replay(t, page(bad)), func() bool { return true }); err == nil {
			t.Fatal("invalid turn accepted despite attachments")
		}
	}
}
