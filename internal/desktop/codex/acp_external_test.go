package codex_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/task"
)

// Uses a real adapter and a synthetic Responses endpoint. No real profile or model.
func TestInstalledACP(t *testing.T) {
	path := os.Getenv("TP_TEST_ACP")
	bundled := os.Getenv("TP_TEST_BUNDLED_ACP") == "1"
	if bundled {
		path = ""
		t.Setenv("PATH", filepath.Join(os.Getenv("SystemRoot"), "System32"))
		t.Setenv("NODE_OPTIONS", "--require=must-not-load-global-addons")
		t.Setenv("NODE_PATH", "")
	} else if path == "" {
		t.Skip("set TP_TEST_ACP to a local codex-acp executable or JS entrypoint")
	}
	home := t.TempDir()
	for _, k := range []string{"CODEX_HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(k, home)
	}
	for _, k := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_CONFIG", "CODEX_PATH"} {
		t.Setenv(k, "")
	}
	var count, tools, toolEvents atomic.Int32
	var checkWriter func()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		raw, _ := io.ReadAll(r.Body)
		if count.Add(1) == 1 {
			if checkWriter != nil {
				checkWriter()
			}
			for _, event := range []string{
				`{"type":"response.created","response":{"id":"tool"}}`,
				`{"type":"response.output_item.done","item":{"type":"function_call","name":"get_group_messages","namespace":"mcp__tongpin","arguments":"{}","call_id":"call-test","id":"t1"}}`,
				`{"type":"response.completed","response":{"id":"tool","status":"completed"}}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", event)
			}
			return
		}
		if !strings.Contains(string(raw), "sample-message") {
			t.Error("tool result did not reach the model")
		}
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"r1"}}`,
			`{"type":"response.output_item.added","item":{"type":"message","id":"m1","role":"assistant","phase":"final_answer","content":[]}}`,
			`{"type":"response.output_text.delta","item_id":"m1","delta":"合成应答"}`,
			`{"type":"response.output_item.done","item":{"type":"message","id":"m1","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"合成应答"}]}}`,
			`{"type":"response.completed","response":{"id":"r1","status":"completed"}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer server.Close()
	t.Setenv("OPENAI_BASE_URL", server.URL+"/v1")
	for k, v := range map[string]string{"auth.json": `{"OPENAI_API_KEY":"local-test-placeholder"}`, "config.toml": fmt.Sprintf(`model_provider = "fixture"
[model_providers.fixture]
name = "fixture"
base_url = "%s/v1"
wire_api = "responses"
`, server.URL)} {
		if err := os.WriteFile(filepath.Join(home, k), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	adapter, err := codex.ResolveAdapter(path)
	if err != nil {
		t.Fatal(err)
	}
	if bundled && (!adapter.Bundled || os.Getenv("TP_TEST_CODEX_BIN") == "") {
		t.Fatal("require adjacent private runtime and explicit test Codex")
	}
	cfg := codex.Config{ACP: adapter, Exe: os.Getenv("TP_TEST_CODEX_BIN"), CWD: t.TempDir(), GroupTools: task.GroupTools(), DeveloperInstructions: "仅使用合成数据。"}
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	var saved codex.TurnRef
	id, err := cfg.Prepare(ctx, "new", "", "Samples")
	if err != nil {
		t.Fatal("prepare", err)
	}
	if models, err := cfg.Models(ctx); err != nil || len(models) == 0 {
		t.Fatal("models", err)
	}
	cfg.ManagedID = id
	if _, err := cfg.Inspect(ctx, id); err != nil {
		t.Errorf("empty session: %v", err)
	}
	if bundled {
		// The first client is inside a turn. The second must not checkpoint or send.
		checkWriter = func() {
			second := codex.NewRuntime(cfg, nil)
			defer second.Close()
			_, err := second.Ask(ctx, id, "不可投递", codex.Options{Save: func(codex.TurnRef) error {
				t.Error("writer collision reached checkpoint")
				return codex.ErrMismatch
			}})
			if !errors.Is(err, codex.ErrWriterBusy) {
				t.Errorf("writer collision: %v", err)
			}
			if count.Load() != 1 {
				t.Error("writer conflict triggered another model request")
			}
		}
	}
	var rt *codex.Runtime
	rt = codex.NewRuntime(cfg, func(e codex.Event) {
		t.Log("event", e.Kind, e.Method)
		if e.Kind == "tool" {
			toolEvents.Add(1)
		}
		if e.Kind == "approval" {
			go func() {
				if err := rt.Respond(ctx, e.ID, "accept", nil); err != nil {
					t.Error(err)
				}
			}()
		}
	})
	defer rt.Close()
	ans, err := rt.Ask(ctx, id, "测试", codex.Options{Save: func(ref codex.TurnRef) error { saved = ref; return nil }, GroupTurn: "group", Settings: codex.Settings{Sandbox: "readOnly"}, Tool: func(_ context.Context, name string, _ json.RawMessage) (codex.ToolResult, error) {
		if name != "get_group_messages" {
			t.Error("wrong tool")
		}
		tools.Add(1)
		return codex.ToolResult{Text: "sample-message"}, nil
	}})
	if toolEvents.Load() == 0 {
		t.Error("missing local tool activity")
	}
	if tools.Load() != 1 || err != nil || ans.Text != "合成应答" {
		t.Fatalf("resume and prompt %v %d tools=%d", err, len(ans.Text), tools.Load())
	}
	{
		before := count.Load()
		recovered, err := rt.Ask(ctx, id, "", codex.Options{Previous: &saved})
		if err != nil || recovered != ans || count.Load() != before {
			t.Fatal("recovery duplicated input or lost the answer", err, before, count.Load(), recovered == ans)
		}
	}

	if hist, err := cfg.History(ctx, id, ""); err != nil || len(hist.Entries) < 2 {
		t.Fatal("history", err)
	}
	if plan, err := cfg.PlanCopy(ctx, id); err != nil || plan.ImportedTurns() != 1 {
		t.Fatal("copy", err)
	}
	if page, err := cfg.Sources(ctx, ""); err != nil || len(page.Threads) != 1 {
		t.Fatal("list", err, len(page.Threads))
	}
}
