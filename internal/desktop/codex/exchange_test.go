package codex

import (
	"errors"
	"strings"
	"testing"
)

func TestExchange(t *testing.T) {
	cfg := server(t, "normal")
	var saved TurnRef
	ans, err := cfg.Ask(t.Context(), "branch", "你好", Options{GroupTurn: "grp", Save: func(ref TurnRef) error { saved = ref; return nil }})
	if err != nil || ans.Text != "答复 #1" || saved.TurnID == "" || saved.TurnID != ans.TurnID {
		t.Fatal(err, ans)
	}
	if got := methods(t, cfg); strings.Count(got, "session/prompt") != 1 || !strings.Contains(got, "_session/read") {
		t.Fatal(got)
	}
}
func TestNoPromptBeforeCheckpoint(t *testing.T) {
	cfg := server(t, "normal")
	stop := errors.New("checkpoint")
	_, err := cfg.Ask(t.Context(), "branch", "test", Options{Save: func(TurnRef) error { return stop }})
	if !errors.Is(err, stop) || strings.Contains(methods(t, cfg), "session/prompt") {
		t.Fatal(err)
	}
}
func TestRequireCapabilityAndMode(t *testing.T) {
	for _, s := range []string{"unsupported", "mode"} {
		cfg := server(t, s)
		_, err := cfg.Ask(t.Context(), "branch", "test", Options{})
		if !errors.Is(err, ErrACPCapability) || strings.Contains(methods(t, cfg), "session/prompt") {
			t.Fatal(s, err)
		}
	}
}
