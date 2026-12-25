package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	input     = `{"type":"userMessage","clientId":"client-a","content":[{"type":"text","text":"群问题"}]}`
	final     = `{"type":"agentMessage","phase":"final_answer","text":"  公开回复  "}`
	completed = `{"id":"turn-a","status":"completed","items":[` + input + `,{"type":"agentMessage","phase":"commentary","text":"内部记录"},` + final + `]}`
)

func page(turns string) string { return `{"data":[` + turns + `],"nextCursor":null}` }

func replay(t *testing.T, pages ...string) Call {
	t.Helper()
	var cursor any
	return func(_ context.Context, method string, params, out any) error {
		t.Helper()
		p := params.(map[string]any)
		if method != "thread/turns/list" || p["threadId"] != "thread-a" || p["itemsView"] != "full" || p["sortDirection"] != "desc" || p["deferImages"] != true || len(pages) == 0 {
			t.Fatalf("unexpected request %s: %v", method, p)
		}
		raw := pages[0]
		pages = pages[1:]
		if p["cursor"] != cursor {
			t.Fatal("wrong cursor")
		}
		cursor = nil
		if strings.Contains(raw, `"nextCursor":"older"`) {
			cursor = "older"
		}
		return json.Unmarshal([]byte(raw), out)
	}
}

func TestReadTurn(t *testing.T) {
	for _, turnID := range []string{"turn-a", ""} {
		ref := TurnRef{ThreadID: "thread-a", ClientID: "client-a", TurnID: turnID}
		private := `{"data":[{"id":"private","status":"completed","items":[{"type":"userMessage"},{"type":"agentMessage","phase":"final_answer","text":"私人答复"}]}],"nextCursor":"older"}`
		got, err := ReadTurn(t.Context(), ref, replay(t, private, page(completed)))
		if err != nil || got != (Answer{TurnID: "turn-a", Text: "公开回复"}) {
			t.Fatal(got, err)
		}
	}
}

func TestQueuedInput(t *testing.T) {
	ref := TurnRef{ThreadID: "thread-a", ClientID: "client-a"}
	read := replay(t, page(""), page(`{"id":"turn-a","status":"inProgress","items":[`+input+`,`+final+`]}`), page(`{"id":"turn-a","status":"interrupted","completedAt":null,"items":[`+input+`]}`), page(completed))
	for _, want := range []Answer{{}, {TurnID: "turn-a"}, {TurnID: "turn-a"}, {TurnID: "turn-a", Text: "公开回复"}} {
		got, err := ReadTurn(t.Context(), ref, read)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
		ref.TurnID = got.TurnID
	}
}

func TestBlockUnsafeTurn(t *testing.T) {
	ref := TurnRef{ThreadID: "thread-a", ClientID: "client-a", TurnID: "turn-a"}
	for _, tc := range []struct {
		name, turns string
		want        error
	}{
		{"steer", strings.Replace(completed, input, input+`,{"type":"userMessage"}`, 1), ErrMismatch},
		{"different turn", strings.Replace(completed, "turn-a", "turn-b", 1), ErrMismatch},
		{"duplicate input", completed + "," + completed, ErrMismatch},
		{"duplicate final", strings.Replace(completed, final, final+","+final, 1), ErrFinal},
		{"only commentary", strings.Replace(completed, final, `{"type":"commandExecution","text":"private"}`, 1), ErrFinal},
		{"empty final", strings.Replace(completed, "公开回复", "", 1), ErrFinal},
		{"interrupted", strings.Replace(completed, `"completed"`, `"interrupted","completedAt":42`, 1), ErrInterrupted},
		{"failed", strings.Replace(completed, "completed", "failed", 1), ErrInterrupted},
		{"completed with error", strings.Replace(completed, `"completed"`, `"completed","error":{"message":"private"}`, 1), ErrInterrupted},
		{"conflicting ID", completed + "," + strings.Replace(completed, "client-a", "other", 1), ErrMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadTurn(t.Context(), ref, replay(t, page(tc.turns)))
			if !errors.Is(err, tc.want) || got != (Answer{}) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestReadStops(t *testing.T) {
	ref := TurnRef{ThreadID: "thread-a", ClientID: "client-a", StartedAt: time.Unix(1000, 0)}
	old := `{"data":[{"id":"old","startedAt":939}],"nextCursor":"older"}`
	if got, err := ReadTurn(t.Context(), ref, replay(t, old)); err != nil || got != (Answer{}) {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadTurn(ctx, ref, replay(t)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	lost := errors.New("lost connection")
	if _, err := ReadTurn(t.Context(), ref, func(context.Context, string, any, any) error { return lost }); !errors.Is(err, lost) {
		t.Fatal(err)
	}
}
