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
