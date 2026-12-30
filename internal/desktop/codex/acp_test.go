package codex

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestACPToolEvents(t *testing.T) {
	var states []string
	r := NewRuntime(Config{}, func(e Event) {
		if e.Kind == "progress" {
			states = append(states, e.Method)
		}
	})
	r.op = &operation{}
	a := acpSession{runtime: r, id: "test", live: true, tools: map[string]string{}}
	update := func(session, kind, id, status string) {
		params, _ := json.Marshal(object{"sessionId": session, "update": object{"sessionUpdate": "tool_call_update", "toolCallId": id, "kind": kind, "status": status}})
		a.handle(nil, frame{Method: "session/update", Params: params})
	}
	update("other", "edit", "a", "in_progress")
	update("test", "read", "a", "in_progress")
	update("test", "search", "b", "in_progress")
	update("test", "", "b", "completed")
	update("test", "", "a", "failed")
	if !slices.Equal(states, []string{"read", "search", "read", "running"}) {
		t.Fatal(states)
	}
}

func TestACPRejectsWrongScope(t *testing.T) {
	a := acpSession{id: "test", server: "srv", live: true, cfg: Config{GroupTools: []object{{"name": "read_attachment"}}}}
	a.opts.Tool = func(context.Context, string, json.RawMessage) (ToolResult, error) {
		t.Error("out-of-scope tool")
		return ToolResult{}, nil
	}
	for _, bad := range []string{"sessionId", "serverId", "toolCallId", "name"} {
		p := object{"sessionId": "test", "serverId": "srv", "toolCallId": "call", "method": "tools/call", "params": object{"name": "read_attachment"}}
		if bad == "name" {
			p["params"] = object{"name": "unknown"}
		} else {
			delete(p, bad)
		}
		raw, _ := json.Marshal(p)
		if a.mcp(nil, frame{ID: json.RawMessage("0"), Params: raw}) {
			t.Fatal(bad)
		}
	}
}

func TestACPAnswerIsolation(t *testing.T) {
	ref := TurnRef{ClientID: "a", ThreadID: "session", TurnID: "acp-1"}
	for _, extra := range []bool{false, true} {
		list := []record{{Kind: "user", Text: acpMarker("a") + "question"}, {Kind: "answer", Phase: "commentary", Text: "internal"}}
		if extra {
			list = append(list, record{Kind: "user", Text: "foreign"})
		}
		list = append(list, record{Kind: "answer", Phase: "final_answer", Text: "done"})
		ans, err := matchAnswer(list, ref, false)
		if extra && !errors.Is(err, ErrMismatch) || !extra && (err != nil || ans.Text != "done" || ans.TurnID != ref.TurnID) {
			t.Fatal(ans, err)
		}
	}
}
