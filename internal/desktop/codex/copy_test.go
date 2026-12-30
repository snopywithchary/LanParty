package codex

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCopyPlan(t *testing.T) {
	cfg := server(t, "copy")
	plan, err := cfg.PlanCopy(t.Context(), "source")
	if err != nil || plan.ImportedTurns() != 2 || !strings.Contains(plan.Context(), "第一条答复") {
		t.Fatal(err)
	}
	if strings.Contains(methods(t, cfg), "session/new") {
		t.Fatal("mutated source")
	}
}
func TestCopyOversizeTurn(t *testing.T) {
	records := []record{{Kind: "user", Text: acpMarker("1") + "[本机]\nhello" + ImportHeader + "secret"}, {Kind: "answer", Phase: "commentary", Text: "private"}, {Kind: "answer", Phase: "final_answer", Text: strings.Repeat("文", maxCopyBytes)}, {Kind: "user", Text: "[群聊]input"}, {Kind: "answer", Phase: "final_answer", Text: "private"}, {Kind: "user", Text: "unfinished"}}
	pairs := copyPairs(records)
	if len(pairs) != 1 || pairs[0].Question != "hello" || !utf8.ValidString(pairs[0].Answer) || len(pairs[0].Answer) > maxCopyBytes-5 {
		t.Fatal("copy boundary")
	}
}
