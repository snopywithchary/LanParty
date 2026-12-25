package codex

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Both a direct acknowledgement and a read-back must pin the original
// submission, never substitute a different input after a disconnect.
func checkTurnCheckpoints(t *testing.T, refs []TurnRef, answer Answer) {
	t.Helper()
	if len(refs) != 2 || refs[0].ThreadID != "branch" || refs[0].ClientID == "" ||
		refs[0].TurnID != "" || refs[0].StartedAt.IsZero() ||
		refs[1].ThreadID != refs[0].ThreadID || refs[1].ClientID != refs[0].ClientID ||
		refs[1].TurnID != answer.TurnID {
		t.Fatal("unexpected submission and turn checkpoints", refs)
	}
}

func TestExchange(t *testing.T) {
	for _, tc := range []struct{ scenario, route, modes string }{
		{"idle", "turn/start", "direct"},
		{"busy", "thread/queue/add", "queue"},
		{"locked", "thread/queue/add", "queue,direct"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			cfg := server(t, tc.scenario)
			var refs []TurnRef
			var modes []string
			opts := Options{
				Interval: 100 * time.Millisecond,
				Mode:     func(mode string) { modes = append(modes, mode) },
				Save: func(ref TurnRef) error {
					if strings.Contains(methods(t, cfg), tc.route) != (len(refs) > 0) {
						t.Fatal("wrong checkpoint order")
					}
					refs = append(refs, ref)
					return nil
				},
			}
			// Keep the real per-RPC deadlines. Process startup, polling and
			// shutdown must not share a shorter test deadline.
			answer, err := cfg.Ask(t.Context(), "branch", "问题", opts)
			if err != nil || answer.Text != "公开回复" || answer.TurnID != "turn-a" {
				t.Fatal(answer, err)
			}
			checkTurnCheckpoints(t, refs, answer)
			if strings.Join(modes, ",") != tc.modes {
				t.Fatal(modes)
			}
			trace := methods(t, cfg)
			if strings.Count(trace, tc.route) != 1 || strings.Count(trace, "thread/queue/add")+strings.Count(trace, "turn/start") != 1 || !strings.HasSuffix(trace, " exit") {
				t.Fatal(trace)
			}
			if tc.scenario == "locked" && strings.Count(trace, "thread/resume") != 2 {
				t.Fatal(trace)
			}
		})
	}
}

func TestNoResubmit(t *testing.T) {
	for scenario, want := range map[string]error{"lost-ack": ErrDisconnected, "other-lock": ErrRequest, "steer": ErrMismatch, "no-queue": ErrUnsupported, "bad-queue": ErrMismatch} {
		t.Run(scenario, func(t *testing.T) {
			cfg := server(t, scenario)
			var saved TurnRef
			opts := Options{Save: func(ref TurnRef) error { saved = ref; return nil }}
			got, err := cfg.Ask(t.Context(), "branch", "问题", opts)
			if !errors.Is(err, want) || got != (Answer{}) || strings.Contains(err.Error(), "private") {
				t.Fatal(got, err)
			}
			trace := methods(t, cfg)
			count := strings.Count(trace, "thread/queue/add") + strings.Count(trace, "turn/start")
			if scenario == "other-lock" || scenario == "no-queue" {
				if count != 0 || saved.ClientID != "" {
					t.Fatal(trace)
				}
			} else if count != 1 || saved.ClientID == "" {
				t.Fatal(trace)
			}
			if scenario == "lost-ack" {
				t.Setenv("TP_CODEX_RECOVER", saved.ClientID)
				previous := saved
				opts.Previous = &previous
				answer, err := cfg.Ask(t.Context(), "branch", "", opts)
				if err != nil || answer.Text != "公开回复" || saved.TurnID != answer.TurnID {
					t.Fatal(answer, err)
				}
				if got := strings.TrimPrefix(methods(t, cfg), trace); got != " initialize initialized thread/read thread/turns/list exit" {
					t.Fatal(got)
				}
				if _, err := cfg.Ask(t.Context(), "another", "", opts); !errors.Is(err, ErrMismatch) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestSaveAndCancellation(t *testing.T) {
	for _, scenario := range []string{"save", "pin", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := server(t, scenario)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failure := errors.New("checkpoint unavailable")
			opts := Options{
				Save: func(ref TurnRef) error {
					if scenario == "save" || scenario == "pin" && ref.TurnID != "" {
						return failure
					}
					if scenario == "cancel" {
						cancel()
					}
					return nil
				},
			}
			got, err := cfg.Ask(ctx, "branch", "问题", opts)
			want := failure
			if scenario == "cancel" {
				want = context.Canceled
			}
			if !errors.Is(err, want) || got != (Answer{}) {
				t.Fatal(got, err)
			}
			trace := methods(t, cfg)
			if strings.Contains(trace, "turn/start") != (scenario == "pin") || strings.Contains(trace, "thread/turns/list") {
				t.Fatal(trace)
			}
		})
	}
}

func TestReadTurnRejectsPartialOrAmbiguous(t *testing.T) {
	ref := TurnRef{ThreadID: "thread-a", ClientID: "client-a", TurnID: "turn-a"}
	for _, tc := range []struct {
		name  string
		pages []string
		want  error
	}{
		{"summary", []string{page(strings.Replace(completed, `"items":`, `"itemsView":"summary","items":`, 1))}, ErrUnsupported},
		{"other-input", []string{page(strings.Replace(completed, "client-a", "other", 1))}, ErrMismatch},
		{"duplicate across pages", []string{`{"data":[` + completed + `],"nextCursor":"older"}`, page(completed)}, ErrMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadTurn(t.Context(), ref, replay(t, tc.pages...))
			if !errors.Is(err, tc.want) || got != (Answer{}) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestResumeArchivedSession(t *testing.T) {
	for _, tc := range []struct {
		message string
		want    error
	}{
		{"session branch is archived. Run an unarchive command first.", ErrArchived},
		{"session other is archived.", ErrRequest},
		{"session branch is unavailable.", ErrRequest},
	} {
		call := func(_ context.Context, method string, _, _ any) error {
			if method != "thread/resume" {
				t.Fatalf("unexpected RPC %s", method)
			}
			return &rpcError{Code: -32600, Message: tc.message}
		}
		state, err := (Config{}).resume(t.Context(), call, "branch")
		if state != "" || !errors.Is(err, tc.want) || strings.Contains(err.Error(), "branch") {
			t.Fatalf("state=%q error=%v", state, err)
		}
	}
}
