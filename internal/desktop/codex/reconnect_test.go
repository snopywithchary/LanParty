package codex

import (
	"errors"
	"strings"
	"testing"
)

func TestRuntimeLostAcknowledgement(t *testing.T) {
	c := server(t, "reconnect")
	rt := NewRuntime(c, nil)
	defer rt.Close()
	var refs []TurnRef
	verifying := false
	// A lost acknowledgement requires two independent process starts. Bound
	// the recovery by its protocol transitions, not their combined duration.
	ans, err := rt.Ask(t.Context(), "branch", "reconnect", Options{
		Save: func(ref TurnRef) error {
			refs = append(refs, ref)
			return nil
		},
		Mode: func(mode string) {
			if mode != "verify" || verifying || len(refs) != 1 {
				t.Fatalf("unexpected recovery transition %q after %d checkpoints", mode, len(refs))
			}
			verifying = true
		},
	})
	if err != nil || !verifying || ans.Text != "公开回复" || ans.TurnID != "turn-a" {
		t.Fatal(ans, refs, err)
	}
	checkTurnCheckpoints(t, refs, ans)
	rt.Close()
	const want = "initialize initialized thread/read thread/resume turn/start exit " +
		"initialize initialized thread/read thread/turns/list exit"
	if got := methods(t, c); got != want {
		t.Fatalf("recovery must only read back the submitted turn, got %s", got)
	}
}

func TestForeignEarlyPrompt(t *testing.T) {
	c := server(t, "foreign-prompt")
	rt := NewRuntime(c, func(e Event) {
		if e.Kind == "approval" || strings.Contains(e.Text, "private") {
			t.Error("exposed request for unrelated turn")
		}
	})
	defer rt.Close()
	answer, err := rt.Ask(t.Context(), "branch", "ok", Options{})
	if err != nil || answer.TurnID != "turn-a" || answer.Text != "公开回复" {
		t.Fatal(answer, err)
	}
}

func TestAccountLimit(t *testing.T) {
	c := server(t, "quota")
	rt := NewRuntime(c, nil)
	defer rt.Close()
	_, err := rt.Ask(t.Context(), "branch", "quota", Options{})
	if !errors.Is(err, ErrAccount) || !errors.Is(err, ErrAccountRejected) || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}
