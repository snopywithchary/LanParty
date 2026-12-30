package codex

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestAttachmentOnlyTurnRequiresValidatedOutput(t *testing.T) {
	cfg := server(t, "empty")
	for _, ok := range []bool{true, false} {
		a, err := cfg.Ask(t.Context(), "branch", "input", Options{GroupTurn: "g", HasAttachments: func() bool { return ok }})
		if ok && (err != nil || !a.AttachmentsOnly) || !ok && !errors.Is(err, ErrFinal) {
			t.Fatal(a, err)
		}
	}
}

func TestToolListAfterSetup(t *testing.T) {
	cfg := server(t, "late-tools")
	cfg.GroupTools = []object{{"name": "get_group_messages"}}
	ans, err := cfg.Ask(t.Context(), "branch", "test", Options{GroupTurn: "group", Tool: func(context.Context, string, json.RawMessage) (ToolResult, error) {
		t.Error("registration must not execute a tool")
		return ToolResult{}, nil
	}})
	if err != nil || ans.Text != "答复 #1" {
		t.Fatal(ans, err)
	}
}
