package codex

import (
	"errors"
	"strings"
	"testing"
)

func TestRuntimeLostAcknowledgement(t *testing.T) {
	cfg := server(t, "disconnect")
	var saved TurnRef
	_, err := cfg.Ask(t.Context(), "branch", "test", Options{Save: func(r TurnRef) error { saved = r; return nil }})
	if !errors.Is(err, ErrDisconnected) {
		t.Fatal(err)
	}
	ans, err := cfg.Ask(t.Context(), "branch", "", Options{Previous: &saved})
	if err != nil || ans.Text != "答复 #1" || strings.Count(methods(t, cfg), "session/prompt") != 1 {
		t.Fatal(err, ans)
	}
}
func TestLegacyTurnDoesNotResubmit(t *testing.T) {
	_, err := (Config{}).Ask(t.Context(), "branch", "question", Options{Previous: &TurnRef{ThreadID: "branch", ClientID: "id", TurnID: "old"}})
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
}
func TestAccountLimit(t *testing.T) {
	e := &rpcError{Code: -32000, Message: "usage limit private"}
	if !errors.Is(e, ErrAccount) || strings.Contains(e.Error(), "private") {
		t.Fatal(e)
	}
}
