package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/task"
)

// Opt-in only. Uses the signed-in CLI, a clean temporary project and threads
// created here. Never accepts a user's thread ID or prints model text.
func TestLiveAppServer(t *testing.T) {
	exe := os.Getenv("TONGPIN_LIVE_CODEX")
	if exe == "" {
		t.Skip("set TONGPIN_LIVE_CODEX to a verified CLI to use real model calls")
	}
	cfg := Config{Exe: exe, CWD: t.TempDir()}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	if err := cfg.Check(ctx, ""); err != nil {
		t.Fatal("initialize", err)
	}
	created := map[string]bool{}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		if len(created) > 0 {
			err := cfg.withServer(cleanup, func(call Call) error {
				for id := range created {
					if err := call(cleanup, "thread/archive", object{"threadId": id}, &struct{}{}); err != nil {
						t.Errorf("test thread archive: %v", err)
					}
				}
				return nil
			})
			if err != nil {
				t.Errorf("archive service: %v", err)
			}
		}
	}()
	checkCreated := func(mode, id string, err error) string {
		if id != "" {
			created[id] = true
		}
		if err != nil {
			t.Fatal(mode, err)
		}
		if err := cfg.Check(ctx, id); err != nil {
			t.Fatalf("cannot reopen %s after stdio exit: %v", mode, err)
		}
		t.Log(mode, "reopened")
		return id
	}
	id, err := cfg.Prepare(ctx, "new", "", "联调验证 new")
	source := checkCreated("new", id, err)
	key := "LAN" + strings.ToUpper(clientID()[:8])
	ask := func(id, prompt, want, mode string) (TurnRef, error) {
		var ref TurnRef
		seen := ""
		ans, err := cfg.Ask(ctx, id, prompt, Options{
			Mode: func(s string) {
				if seen == "" {
					seen = s
				}
				t.Log("route", s)
			},
			Save: func(r TurnRef) error {
				if r.ClientID == "" || r.ThreadID != id || ref.ClientID != "" && r.ClientID != ref.ClientID {
					return ErrMismatch
				}
				ref = r
				return nil
			},
		})
		if err != nil {
			return ref, err
		}
		if seen != mode || ref.TurnID == "" || ref.TurnID != ans.TurnID || strings.TrimSpace(ans.Text) != want {
			return ref, fmt.Errorf("mode=%s, turnMatched=%v, answerMatched=%v", seen, ref.TurnID != "" && ref.TurnID == ans.TurnID, strings.TrimSpace(ans.Text) == want)
		}
		return ref, nil
	}
	if _, err := ask(source, "这是隔离验证。记住测试标记 "+key+"。只回复 SEEDOK，不调用工具。", "SEEDOK", "direct"); err != nil {
		t.Fatal("seed", err)
	}
	copyCfg := cfg
	copyCfg.DynamicTools = task.GroupTools()
	plan, err := copyCfg.PlanCopy(ctx, source)
	if err != nil || plan.ImportedTurns() != 1 {
		t.Fatal("expected the seed turn in the copy", err)
	}
	id, err = plan.Prepare(ctx, "new", "", "联调验证 copy")
	branch := checkCreated("copy", id, err)
	if branch == source {
		t.Fatal("copy reused source")
	}
	t.Run("inheritance", func(t *testing.T) {
		ref, err := ask(branch, "不要使用工具。只回复上一轮要求记住的测试标记。", key, "direct")
		if err != nil {
			t.Fatal(err)
		}
		ans, err := cfg.Ask(ctx, branch, "", Options{Previous: &ref, Mode: func(string) { t.Error("read-only recovery submitted a turn") }})
		if err != nil || ans.Text != key || ans.TurnID != ref.TurnID {
			t.Fatalf("recovery mismatch: %v", err)
		}
	})
	t.Run("external_writer", func(t *testing.T) {
		err := cfg.withServer(ctx, func(call Call) error {
			state, err := cfg.resume(ctx, call, branch)
			if err != nil {
				return err
			}
			if state != "idle" {
				return fmt.Errorf("writer state %s", state)
			}
			_, err = ask(branch, "不要使用工具。只回复 QUEUEOK。", "QUEUEOK", "queue")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = ask(branch, "不要使用工具。只回复 BACKOK。", "BACKOK", "direct")
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("steer", func(t *testing.T) {
		steered := false
		err := cfg.withServer(ctx, func(call Call) error {
			_, err := cfg.exchange(ctx, call, branch, "不要使用工具。请用中文写大约 150 字来描述海风。", Options{Save: func(r TurnRef) error {
				if r.TurnID == "" || steered {
					return nil
				}
				p := object{"threadId": branch, "expectedTurnId": r.TurnID, "input": []object{{"type": "text", "text": "改为只回复 MIDOK，不使用工具。", "text_elements": []string{}}}}
				if err := call(ctx, "turn/steer", p, &struct{}{}); err != nil {
					return err
				}
				steered = true
				return nil
			}})
			return err
		})
		if !steered || !errors.Is(err, ErrMismatch) {
			t.Fatalf("steered=%v, expected intercept, got %v", steered, err)
		}
	})
}
