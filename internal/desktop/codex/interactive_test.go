package codex

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestApprovalAndSteer(t *testing.T) {
	c := server(t, "interactive")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	events := make(chan Event, 16)
	rt := NewRuntime(c, func(e Event) { events <- e })
	defer rt.Close()
	var ref TurnRef
	done := make(chan error, 1)
	go func() {
		a, err := rt.Ask(ctx, "branch", "问题", Options{Settings: Settings{Model: "sample", Reviewer: "user", Sandbox: "readOnly", Effort: "medium"}, Save: func(v TurnRef) error { ref = v; return nil }})
		if err == nil && a.Text != "公开回复" {
			err = ErrFinal
		}
		done <- err
	}()
	var request string
	for {
		select {
		case <-ctx.Done():
			t.Fatal("protocol timeout")
		case e := <-events:
			if e.Kind == "approval" {
				request = e.ID
			}
			if e.Kind == "text" && e.Text == "审批期间仍可读取" {
				if request == "" {
					t.Fatal("lost command")
				}
				if err := rt.InterruptTurn(ctx, "stale-turn"); !errors.Is(err, ErrInactive) {
					t.Fatal("stopped a different turn", err)
				}
				if rt.Respond(ctx, request, "acceptForSession", nil) == nil {
					t.Fatal("unavailable decision")
				}
				if err := rt.Respond(ctx, request, "accept", nil); err != nil {
					t.Fatal(err)
				}
				if rt.Respond(ctx, request, "accept", nil) == nil {
					t.Fatal("stale request")
				}
				if err := rt.Steer(ctx, "补充", nil); err != nil {
					t.Fatal(err)
				}
			}
		case err := <-done:
			if err != nil || len(ref.InputIDs) != 1 || ref.TurnID != "turn-a" {
				t.Fatal(err, ref)
			}
			if err := rt.Steer(ctx, "过期", nil); err == nil {
				t.Fatal("stale steer")
			}
			if _, err := rt.Ask(ctx, "branch", "第二次", Options{Settings: Settings{Model: "sample", Reviewer: "user", Sandbox: "readOnly", Effort: "medium"}}); !errors.Is(err, ErrInterrupted) {
				t.Fatal("unexpected second turn", err)
			}
			rt.Close()
			if strings.Count(methods(t, c), " initialize ") > 0 || strings.Count(methods(t, c), "turn/start") != 2 {
				t.Fatal(methods(t, c))
			}
			return
		}
	}
}

func TestControlRequiresConfirmedTurn(t *testing.T) {
	for _, scenario := range []string{"idle", "locked"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := server(t, scenario)
			rt := NewRuntime(cfg, nil)
			defer rt.Close()
			var checkpoint TurnRef
			seen := false
			answer, err := rt.Ask(t.Context(), "branch", "请核对", Options{
				Interval: 100 * time.Millisecond,
				Save: func(ref TurnRef) error {
					if rt.DirectTurn() != "" {
						t.Error("offered controls before the turn was saved")
					}
					checkpoint = ref
					return nil
				},
				Mode: func(mode string) {
					if mode != "direct" {
						return
					}
					if seen || checkpoint.TurnID == "" || rt.DirectTurn() != checkpoint.TurnID {
						t.Error("offered controls without one confirmed, durable turn")
					}
					seen = true
				},
			})
			if err != nil || !seen || answer.TurnID != checkpoint.TurnID {
				t.Fatal("missing or mismatched controlled turn", answer, checkpoint, err)
			}
			if rt.DirectTurn() != "" {
				t.Fatal("completed turn still controllable")
			}
		})
	}
}

func TestLocalReviewEvent(t *testing.T) {
	for _, method := range []string{"item/guardianApprovalReview/completed", "item/autoApprovalReview/completed"} {
		var received []Event
		rt := NewRuntime(Config{}, func(e Event) { received = append(received, e) })
		rt.conn = &connection{}
		rt.op = &operation{thread: "thread", turn: "current", direct: true}
		send := func(turn string) {
			rt.receive(rt.conn, frame{Method: method, Params: []byte(`{"threadId":"thread","turnId":"` + turn + `","review":{"status":"denied","rationale":"范围不符"}}`)})
		}
		send("previous")
		send("current")
		if len(received) != 1 || received[0].Kind != "review" || received[0].Text != "自动审批已拒绝" || received[0].Detail != "范围不符" {
			t.Fatal(method, received)
		}
	}
}

func TestQueuedGroupApproval(t *testing.T) {
	cfg := server(t, "queued-approval")
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	events := make(chan Event, 8)
	rt := NewRuntime(cfg, func(e Event) { events <- e })
	defer func() { cancel(); rt.Close() }()
	done := make(chan error, 1)
	var ref TurnRef
	go func() {
		got, err := rt.Ask(ctx, "branch", "群任务", Options{GroupTurn: "group-a", Interval: 20 * time.Millisecond, Save: func(v TurnRef) error { ref = v; return nil }})
		if err == nil && got.Text != "公开回复" {
			err = ErrFinal
		}
		done <- err
	}()
	var key string
	for {
		select {
		case <-ctx.Done():
			t.Fatal("queued request timed out")
		case e := <-events:
			if e.Kind != "approval" {
				continue
			}
			if key != "" || !ref.Queued || ref.TurnID != "turn-a" || rt.DirectTurn() != "" ||
				!rt.CanRespondToGroup("group-a", e.ID) || rt.CanRespondToGroup("other", e.ID) {
				t.Fatal("missing, repeated or misrouted request")
			}
			key = e.ID
			if !errors.Is(rt.InterruptTurn(ctx, ref.TurnID), ErrInactive) || !errors.Is(rt.Steer(ctx, "test", nil), ErrInactive) {
				t.Fatal("a queued approval granted turn control")
			}
			if rt.Respond(ctx, key, "acceptForSession", nil) == nil {
				t.Fatal("unsupported choice")
			}
			if err := rt.Respond(ctx, key, "accept", nil); err != nil {
				t.Fatal(err)
			}
			if rt.CanRespondToGroup("group-a", key) || rt.Respond(ctx, key, "accept", nil) == nil {
				t.Fatal("answered twice")
			}
		case err := <-done:
			if err != nil || key == "" {
				t.Fatal("missing approval or result", err)
			}
			if trace := methods(t, cfg); strings.Count(trace, "thread/queue/add") != 1 || strings.Contains(trace, "turn/start") {
				t.Fatal(trace)
			}
			return
		}
	}
}

func TestQueuedApprovalScopeAndExpiry(t *testing.T) {
	c := &connection{writes: make(chan outgoing), done: make(chan struct{})}
	var events []Event
	rt := NewRuntime(Config{}, func(e Event) { events = append(events, e) })
	rt.conn = c
	op := &operation{thread: "thread", prompts: map[string]interaction{}}
	rt.op = op
	ask := frame{Method: "item/permissions/requestApproval", ID: []byte("12"), Params: []byte(`{"threadId":"thread","turnId":"t","permissions":{}}`)}
	resolved := frame{Method: "serverRequest/resolved", Params: []byte(`{"threadId":"thread","requestId":12}`)}
	if rt.receive(c, ask) {
		t.Fatal("private queue accepted group approval")
	}
	op.groupTurn = "group"
	if rt.receive(&connection{}, ask) {
		t.Fatal("wrong connection")
	}
	for _, f := range []frame{
		{Method: ask.Method, Params: ask.Params},
		{Method: ask.Method, ID: []byte("null"), Params: ask.Params},
		{Method: ask.Method, ID: ask.ID, Params: []byte(`{"threadId":"other","turnId":"t"}`)},
		{Method: "item/tool/requestUserInput", ID: ask.ID, Params: ask.Params},
		{Method: "item/tool/call", ID: ask.ID, Params: ask.Params},
	} {
		if rt.receive(c, f) {
			t.Fatal("unexpected callback", f.Method)
		}
	}
	rt.receive(c, ask)
	rt.receive(c, resolved)
	Options{runtime: rt, op: op}.bind("t")
	rt.receive(c, ask)
	if len(events) != 0 {
		t.Fatal("revived an already resolved approval")
	}
	ask.ID = []byte("13")
	rt.receive(c, ask)
	rt.receive(c, ask)
	if len(events) != 1 || !rt.CanRespondToGroup("group", events[0].ID) {
		t.Fatal("not exactly one card")
	}
	resolved.Params = []byte(`{"threadId":"thread","requestId":13}`)
	rt.receive(c, resolved)
	rt.receive(c, ask)
	if len(events) != 2 || events[1].Kind != "resolved" || rt.Respond(t.Context(), events[0].ID, "decline", nil) == nil {
		t.Fatal("stale request")
	}
	ask.ID = []byte("14")
	rt.receive(c, ask)
	close(c.done)
	if len(events) != 3 || rt.CanRespondToGroup("group", events[2].ID) || rt.Respond(t.Context(), events[2].ID, "accept", nil) == nil {
		t.Fatal("closed connection")
	}
}

func TestGroupApprovalClosedWithTurn(t *testing.T) {
	var events []Event
	rt := NewRuntime(Config{}, func(e Event) { events = append(events, e) })
	c := &connection{writes: make(chan outgoing), done: make(chan struct{})}
	rt.conn = c
	rt.op = &operation{thread: "thread", turn: "t", groupTurn: "group", prompts: map[string]interaction{}}
	req := frame{ID: []byte(`"rpc"`), Method: "item/commandExecution/requestApproval", Params: []byte(`{"threadId":"thread","turnId":"t","command":"example"}`)}
	rt.receive(c, req)
	rt.receive(c, frame{Method: "turn/completed", Params: []byte(`{"threadId":"thread","turn":{"id":"t","status":"completed"}}`)})
	rt.receive(c, req)
	if len(events) != 2 || events[0].Kind != "approval" || events[1].Kind != "resolved" || events[0].ID != events[1].ID || rt.CanRespondToGroup("group", events[0].ID) {
		t.Fatal("approval survived completion", events)
	}
}
