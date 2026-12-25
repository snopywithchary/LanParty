package codex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/task"
)

// Run the installed CLI against a disposable loopback Responses endpoint.
// Never load a signed-in profile, call a cloud model or reuse a user thread.
func isolatedServer(t *testing.T, gate func(context.Context, int32)) (Config, *atomic.Int32) {
	t.Helper()
	return isolatedProvider(t, gate, nil, false)
}
func isolatedProvider(t *testing.T, gate func(context.Context, int32), tool object, review bool) (Config, *atomic.Int32) {
	return isolatedResponses(t, gate, tool, review, nil)
}

func isolatedResponses(t *testing.T, gate func(context.Context, int32), tool object, review bool, plan func(int32, *http.Request) object) (Config, *atomic.Int32) {
	t.Helper()
	exe := os.Getenv("TONGPIN_ISOLATED_CODEX")
	if !filepath.IsAbs(exe) {
		t.Skip("set TONGPIN_ISOLATED_CODEX to a trusted CLI for the loopback integration test")
	}
	home := t.TempDir()
	cfg := Config{Exe: exe, CWD: t.TempDir()}
	t.Setenv("CODEX_HOME", home)
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", "CODEX_THREAD_ID", "CODEX_INTERNAL_ORIGINATOR_OVERRIDE"} {
		t.Setenv(key, "")
	}
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	for _, key := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY"} {
		t.Setenv(key, "http://127.0.0.1:1")
	}
	calls := new(atomic.Int32)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected credentials on fixture request")
			w.WriteHeader(403)
			return
		}
		n := calls.Add(1)
		answer := fmt.Sprintf("LOCAL_%d", n)
		item := tool
		if n != 1 {
			item = nil
		}
		if plan != nil {
			item = plan(n, r)
		} else if review && n == 2 {
			// Only the synthetic provider makes the decision. The CLI handles the
			// review and must report its rationale and the empty grant itself.
			answer = `{"outcome":"deny","rationale":"Synthetic guard denial","risk_level":"high","user_authorization":"low"}`
		} else if tool != nil && (n == 2 || review && n == 3) {
			checkInteractionOutput(t, r, tool["name"].(string))
		}
		id := fmt.Sprintf("resp_fixture_%d", n)
		msg := object{"id": fmt.Sprintf("msg_fixture_%d", n), "type": "message", "role": "assistant", "status": "completed", "phase": "final_answer", "content": []object{{"type": "output_text", "text": answer, "annotations": []object{}}}}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(kind string, data object) {
			data["type"] = kind
			raw, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
		}
		send("response.created", object{"response": object{"id": id, "status": "in_progress"}})
		if item != nil {
			send("response.output_item.added", object{"output_index": 0, "item": item})
			send("response.output_item.done", object{"output_index": 0, "item": item})
			send("response.completed", object{"response": object{"id": id, "status": "completed", "output": []object{item}}})
			return
		}
		send("response.output_item.added", object{"output_index": 0, "item": object{"type": "message", "id": msg["id"], "role": "assistant", "phase": "final_answer", "content": []object{}}})
		if gate != nil {
			w.(http.Flusher).Flush()
			gate(r.Context(), n)
		}
		send("response.output_text.delta", object{"item_id": msg["id"], "output_index": 0, "content_index": 0, "delta": answer})
		send("response.output_item.done", object{"output_index": 0, "item": msg})
		send("response.completed", object{"response": object{"id": id, "status": "completed", "output": []object{msg}}})
	}))
	t.Cleanup(endpoint.Close)
	config := fmt.Sprintf(`model_provider = "tongpin_test"
model = "gpt-5.2"
approval_policy = "on-request"
sandbox_mode = "read-only"
check_for_update_on_startup = false
web_search = "disabled"
[analytics]
enabled = false
[model_providers.tongpin_test]
name = "Tongpin local test"
base_url = "%s/v1"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = false
request_max_retries = 0
stream_max_retries = 0
`, endpoint.URL)
	// Only this disposable test profile enables the optional reverse RPCs.
	if tool != nil {
		config += "\n[features]\ndefault_mode_request_user_input = true\nrequest_permissions_tool = true\n"
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	return cfg, calls
}

// The CLI must advertise the seven function schemas after a process restart,
// route calls with the correct thread/turn and pass our values back to the
// synthetic provider. No external API, project or signed-in profile is used.
func TestIsolatedGroupTools(t *testing.T) {
	specs := task.GroupTools()
	names := []string{"get_group_messages", "search_group_history", "get_discussion", "list_attachments", "read_attachment", "download_attachment", "attach_file"}
	args := []string{`{"limit":1}`, `{"query":"topic"}`, `{}`, `{"messageId":"question"}`, `{"attachmentId":"file"}`, `{"attachmentId":"file"}`, `{"path":"report.md","text":"example"}`}
	if len(specs) != len(names) {
		t.Fatal("unexpected tool count")
	}
	var serial atomic.Int32
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	imageURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngData.Bytes())
	cfg, calls := isolatedResponses(t, nil, nil, false, func(step int32, r *http.Request) object {
		var body struct {
			Tools []struct{ Name, Type string }
			Input []struct {
				Type   string
				CallID string `json:"call_id"`
				Output json.RawMessage
			}
		}
		var responseBody json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&responseBody); err != nil {
			t.Error(err)
			return nil
		}
		if err := json.Unmarshal(responseBody, &body); err != nil {
			t.Error(err)
			return nil
		}
		registered := 0
		for _, name := range names {
			if slices.ContainsFunc(body.Tools, func(s struct{ Name, Type string }) bool { return s.Name == name && s.Type == "function" }) {
				registered++
			}
		}
		if step == 1 {
			if registered != 0 {
				t.Error("source unexpectedly has group tools")
			}
			return nil
		}
		if bytes.Count(responseBody, []byte("SYNTHETIC_ASSISTANT_POLICY")) != 1 {
			t.Error("expected one assistant policy", step)
		}
		n := int(step) - 1
		if n == 1 || n > len(names)+1 {
			if bytes.Count(responseBody, []byte("SYNTHETIC_SOURCE_QUESTION")) != 1 || bytes.Count(responseBody, []byte(`"LOCAL_1"`)) != 1 {
				t.Error("missing or repeated imported question or answer after reopen")
			}
			t.Logf("request %d advertised %d group tools", n, registered)
		}
		if n <= len(names)+2 && registered != len(names) {
			t.Errorf("tool registration lost on reopen (%d)", registered)
			return nil
		}
		if n >= 2 && n <= len(names)+1 {
			id := fmt.Sprintf("group_call_%d", n-1)
			found := false
			for _, it := range body.Input {
				if it.Type == "function_call_output" && it.CallID == id && strings.Contains(string(it.Output), "RESULT_"+names[n-2]) {
					if names[n-2] == "read_attachment" && !bytes.Contains(responseBody, []byte("data:image/")) {
						t.Errorf("native inputImage lost, synthetic tool output: %.200s", it.Output)
					}
					found = true
				}
			}
			if !found {
				t.Errorf("missing actual dynamic output %s", id)
				return nil
			}
		}
		if n > len(names) {
			return nil
		}
		return object{"type": "function_call", "id": fmt.Sprintf("fc_group_%d", n), "call_id": fmt.Sprintf("group_call_%d", n), "name": names[n-1], "arguments": args[n-1], "status": "completed"}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 110*time.Second)
	defer cancel()
	source, err := cfg.Prepare(ctx, "new", "", "本机来源")
	if err != nil {
		t.Fatal(err)
	}
	// Keep a writer on the source throughout the copy. No source turn may
	// be launched or interrupted by the picker or injection.
	owner := NewRuntime(cfg, nil)
	defer owner.Close()
	if _, err := owner.Ask(ctx, source, "SYNTHETIC_SOURCE_QUESTION", Options{Settings: Settings{Sandbox: "readOnly", Reviewer: "user"}}); err != nil {
		t.Fatal(err)
	}
	picker := Config{Exe: cfg.Exe}
	list, err := picker.Sources(ctx, "")
	if err != nil || !slices.ContainsFunc(list.Threads, func(s Thread) bool { return s.ID == source && sameProject(s.CWD, cfg.CWD) }) {
		t.Fatal("missing source in same-project picker", err)
	}
	cfg.DynamicTools = specs
	cfg.DeveloperInstructions = "SYNTHETIC_ASSISTANT_POLICY"
	plan, err := cfg.PlanCopy(ctx, source)
	if err != nil || len(plan.pairs) != 1 || plan.pairs[0].Question != "SYNTHETIC_SOURCE_QUESTION" || plan.pairs[0].Answer != "LOCAL_1" {
		t.Fatal("missing completed answer", err)
	}
	thread, err := plan.Prepare(ctx, "new", "", "本地群工具")
	if err != nil || thread == source || calls.Load() != 1 {
		t.Fatalf("copy failed, provider requests=%d, err=%v", calls.Load(), err)
	}
	t.Log("copied completed question and answer to an independent thread without a model turn")
	ask := func(id string) {
		t.Helper()
		rt := NewRuntime(cfg, nil)
		defer rt.Close()
		got, err := rt.Ask(ctx, id, "Synthetic group question", Options{Settings: Settings{Sandbox: "readOnly", Reviewer: "user"}, Tool: func(_ context.Context, name string, raw json.RawMessage) (ToolResult, error) {
			i := int(serial.Add(1)) - 1
			if i >= len(names) || name != names[i] || !json.Valid(raw) {
				t.Error("unexpected reverse request", name)
				return ToolResult{}, ErrProtocol
			}
			result := ToolResult{Text: "RESULT_" + name}
			if name == "read_attachment" {
				result.ImageURL = imageURI
			}
			return result, nil
		}})
		if err != nil || !strings.HasPrefix(got.Text, "LOCAL_") {
			t.Fatalf("ask: %v, provider requests=%d", err, calls.Load())
		}
	}
	ask(thread)
	if int(serial.Load()) != len(names) || int(calls.Load()) != len(names)+2 {
		t.Fatal("missing group tool requests", serial.Load(), calls.Load())
	}
	// A second runtime must still have all seven tools after reopening.
	ask(thread)
	after, err := cfg.PlanCopy(ctx, source)
	if err != nil || !slices.Equal(plan.pairs, after.pairs) {
		t.Error("source changed after copy", err)
	}
}

func TestIsolatedAppServer(t *testing.T) {
	cfg, calls := isolatedResponses(t, nil, nil, false, func(n int32, req *http.Request) object {
		var payload json.RawMessage
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Error(err)
			return nil
		}
		if count := bytes.Count(payload, []byte("SYNTHETIC_STATIC_RULE")); count != 1 {
			t.Errorf("request %d: policy count %d", n, count)
		}
		return nil
	})
	cfg.DeveloperInstructions = "SYNTHETIC_STATIC_RULE"
	cfg.DynamicTools = task.GroupTools()
	ctx, cancel := context.WithTimeout(t.Context(), 95*time.Second)
	defer cancel()
	src, err := cfg.Prepare(ctx, "new", "", "本地回环")
	if err != nil {
		t.Fatal("create", err)
	}
	runtime := NewRuntime(cfg, nil)
	defer runtime.Close()
	ask := func(thread, route string, n int) (TurnRef, error) {
		var saved TurnRef
		first := ""
		a, e := runtime.Ask(ctx, thread, "Synthetic prompt", Options{Settings: Settings{Sandbox: "readOnly", Reviewer: "user"}, Mode: func(mode string) {
			if first == "" {
				first = mode
			}
		}, Save: func(ref TurnRef) error { saved = ref; return nil }})
		runtime.Close()
		if e != nil {
			return saved, fmt.Errorf("route=%s, fixture calls=%d: %w", first, calls.Load(), e)
		}
		if first != route || saved.TurnID == "" || saved.TurnID != a.TurnID || a.Text != fmt.Sprintf("LOCAL_%d", n) || int(calls.Load()) != n {
			return saved, fmt.Errorf("unexpected route %s or fixture response, requests=%d", first, calls.Load())
		}
		t.Log("verified", route, n)
		return saved, nil
	}
	if _, err = ask(src, "direct", 1); err != nil {
		t.Fatal("seed", err)
	}
	branch, err := cfg.Prepare(ctx, "new", "", "独立工具会话")
	if err != nil || branch == src {
		t.Fatal("independent session", err)
	}
	ref, err := ask(branch, "direct", 2)
	if err != nil {
		t.Fatal("branch", err)
	}
	a, err := runtime.Ask(ctx, branch, "", Options{Previous: &ref})
	runtime.Close()
	if err != nil || a.Text != "LOCAL_2" || a.TurnID != ref.TurnID || calls.Load() != 2 {
		t.Fatal("read-back", err)
	}
	err = cfg.withServer(ctx, func(call Call) error {
		external := cfg
		external.DeveloperInstructions = ""
		mode, e := external.resume(ctx, call, branch)
		if e != nil {
			return e
		}
		if mode != "idle" {
			return ErrSession
		}
		_, e = ask(branch, "queue", 3)
		return e
	})
	if err != nil {
		t.Fatal("second writer", err)
	}
	if _, err = ask(branch, "direct", 4); err != nil {
		t.Fatal("release", err)
	}
}

// Exercise the exact clientUserMessageId mapping for a steer and the durable
// terminal status after a real interruption. The provider never runs a tool.
func TestIsolatedControls(t *testing.T) {
	for _, op := range []string{"steer", "interrupt"} {
		t.Run(op, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			cfg, calls := isolatedServer(t, func(request context.Context, n int32) {
				if n != 1 {
					return
				}
				close(started)
				select {
				case <-ctx.Done():
				case <-release:
				case <-request.Done():
				}
			})
			thread, e := cfg.Prepare(ctx, "new", "", "回环控制")
			if e != nil {
				cancel()
				t.Fatal("create", e)
			}
			rt := NewRuntime(cfg, nil)
			defer func() { cancel(); rt.Close() }()
			type completed struct {
				answer Answer
				err    error
			}
			done := make(chan completed, 1)
			ready := make(chan struct{}, 1)
			var saved TurnRef
			go func() {
				ans, e := rt.Ask(ctx, thread, "Synthetic turn for "+op, Options{Interval: 125 * time.Millisecond, Settings: Settings{Sandbox: "readOnly"}, Save: func(r TurnRef) error {
					saved = r
					if r.TurnID != "" {
						select {
						case ready <- struct{}{}:
						default:
						}
					}
					return nil
				}})
				done <- completed{ans, e}
			}()
			for _, ch := range []chan struct{}{ready, started} {
				select {
				case <-ch:
				case result := <-done:
					t.Fatal("turn ended early", result.err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if rt.DirectTurn() == "" {
				t.Fatal("lost control of direct turn")
			}
			if op == "interrupt" {
				e = rt.Interrupt(ctx)
			} else {
				e = rt.Steer(ctx, "Synthetic addition", nil)
			}
			close(release)
			if e != nil {
				t.Fatal(op, e)
			}
			result := <-done
			t.Log("provider calls", calls.Load(), "additional inputs", len(saved.InputIDs))
			if op == "interrupt" {
				if !errors.Is(result.err, ErrInterrupted) || result.answer.Text != "" {
					t.Fatal("expected terminal interruption", result.err)
				}
			} else if result.err != nil || result.answer.Text == "" || len(saved.InputIDs) != 1 || result.answer.TurnID != saved.TurnID {
				t.Fatal("steer attribution", result.err)
			}
			if rt.DirectTurn() != "" {
				t.Fatal("finished operation controllable")
			}
		})
	}
}

// Assert what the synthetic provider actually receives before it replies.
// Merely seeing a second request would also pass on a rejected tool schema.
func checkInteractionOutput(t *testing.T, r *http.Request, name string) {
	t.Helper()
	var body struct {
		Input []struct {
			Type   string
			CallID string `json:"call_id"`
			Output json.RawMessage
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error("cannot decode provider input", err)
		return
	}
	for _, item := range body.Input {
		if item.Type != "function_call_output" || item.CallID != "call_fixture" {
			continue
		}
		var text string
		if json.Unmarshal(item.Output, &text) != nil {
			text = string(item.Output)
		}
		switch name {
		case "request_user_input":
			if !strings.Contains(text, "Table") || !strings.Contains(text, "format") {
				t.Error("selected answer missing from tool output")
			}
		case "request_permissions":
			var status struct {
				Permissions map[string]any
				Scope       string
			}
			if json.Unmarshal([]byte(text), &status) != nil || status.Permissions == nil || status.Scope != "turn" {
				t.Error("missing permission response or incorrect scope")
			}
			// CLI 0.167 serializes the absence of grants as null entries.
			for _, grant := range status.Permissions {
				if grant != nil {
					t.Error("unexpected grant after declining permissions")
				}
			}
		case "exec_command":
			if !strings.Contains(strings.ToLower(text), "reject") && !strings.Contains(strings.ToLower(text), "cancel") {
				t.Error("expected command refusal")
			}
		}
		return
	}
	t.Errorf("missing response to %s", name)
}

// No access is granted. The only command proposal prints a constant, and the
// real App Server must wait for and honor the local decline.
func TestIsolatedInteraction(t *testing.T) {
	for _, kind := range []string{"approval", "question", "permission"} {
		t.Run(kind, func(t *testing.T) {
			name := "exec_command"
			params := object{"cmd": `pwsh.exe -NoLogo -NoProfile -Command "Write-Output 'TONGPIN_FIXTURE_ONLY'"`, "sandbox_permissions": "require_escalated", "justification": "Tongpin synthetic permission"}
			if kind == "question" {
				name = "request_user_input"
				params = object{"questions": []object{{"id": "format", "header": "Format", "question": "Synthetic format?", "options": []object{{"label": "Table", "description": "Synthetic table."}, {"label": "Text", "description": "Synthetic text."}}}}}
			}
			if kind == "permission" {
				name = "request_permissions"
				params = object{"reason": "Tongpin synthetic permission", "permissions": object{"file_system": object{"write": []string{t.TempDir()}}}}
			}
			args, _ := json.Marshal(params)
			tool := object{"type": "function_call", "id": "fc_fixture", "call_id": "call_fixture", "name": name, "arguments": string(args), "status": "completed"}
			cfg, calls := isolatedProvider(t, nil, tool, false)
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
			thread, err := cfg.Prepare(ctx, "new", "", "回环交互")
			if err != nil {
				cancel()
				t.Fatal("create", err)
			}
			prompt := make(chan Event, 1)
			rt := NewRuntime(cfg, func(e Event) {
				if e.Kind == "approval" || e.Kind == "question" {
					select {
					case prompt <- e:
					default:
					}
				}
			})
			defer func() { cancel(); rt.Close() }()
			done := make(chan error, 1)
			go func() {
				a, e := rt.Ask(ctx, thread, "Synthetic "+kind, Options{Settings: Settings{Reviewer: "user", Sandbox: "readOnly"}, Interval: 200 * time.Millisecond})
				if e == nil && a.Text != "LOCAL_2" {
					e = ErrFinal
				}
				done <- e
			}()
			responded := false
			decision := "decline"
			for {
				select {
				case e := <-prompt:
					if responded || (e.Kind != kind && !(kind == "permission" && e.Kind == "approval")) || rt.DirectTurn() == "" {
						t.Fatal("wrong reverse request")
					}
					var answers map[string][]string
					if kind == "question" {
						if len(e.Questions) != 1 || e.Questions[0].ID != "format" {
							t.Fatal("question missing")
						}
						answers = map[string][]string{"format": {"Table"}}
					} else if kind == "approval" && !strings.Contains(e.Text+e.Detail, "TONGPIN_FIXTURE_ONLY") {
						t.Fatal("command details missing")
					}
					if kind != "question" {
						t.Log("available decisions", e.Choices)
						if !slices.Contains(e.Choices, decision) && slices.Contains(e.Choices, "cancel") {
							decision = "cancel"
						}
					}
					if err := rt.Respond(ctx, e.ID, decision, answers); err != nil {
						t.Fatal("respond", err)
					}
					responded = true
					if err := rt.Respond(ctx, e.ID, "decline", answers); !errors.Is(err, ErrDecision) && !errors.Is(err, ErrInactive) {
						t.Fatal("duplicate decision")
					}
				case err := <-done:
					if responded && decision == "cancel" && errors.Is(err, ErrInterrupted) && calls.Load() == 1 {
						return
					}
					if err != nil || !responded || calls.Load() != 2 {
						t.Fatal("interaction callback", responded, "provider calls", calls.Load(), err)
					}
					return
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
		})
	}
}

// The only proposed permission points at a disposable empty directory. The
// provider refuses the permission. No shell or file operation is requested.
func TestIsolatedAutoReview(t *testing.T) {
	args, _ := json.Marshal(object{"reason": "Synthetic review", "permissions": object{"file_system": object{"write": []string{t.TempDir()}}}})
	tool := object{"type": "function_call", "id": "fc_fixture", "call_id": "call_fixture", "name": "request_permissions", "arguments": string(args), "status": "completed"}
	cfg, calls := isolatedProvider(t, nil, tool, true)
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
	defer cancel()
	thread, err := cfg.Prepare(ctx, "new", "", "回环自动审批")
	if err != nil {
		t.Fatal(err)
	}
	reviews := make(chan Event, 4)
	rt := NewRuntime(cfg, func(e Event) {
		switch e.Kind {
		case "approval", "question":
			t.Error("unexpected user prompt during automatic review")
			cancel()
		case "review":
			select {
			case reviews <- e:
			default:
				t.Error("too many review events")
			}
		}
	})
	defer rt.Close()
	a, err := rt.Ask(ctx, thread, "Synthetic review", Options{Settings: Settings{Reviewer: "auto_review", Sandbox: "readOnly"}, Interval: 200 * time.Millisecond})
	if err != nil || a.Text != "LOCAL_3" || calls.Load() != 3 {
		t.Errorf("automatic review with %d fixture calls, result error %v", calls.Load(), err)
	}
	select {
	case e := <-reviews:
		if e.Text != "自动审批已拒绝" || !strings.Contains(e.Detail, "Synthetic guard denial") {
			t.Errorf("missing review reason: %q (%d chars)", e.Text, len(e.Detail))
		}
	default:
		t.Error("automatic review missing")
	}
}

// Two independent stdio clients share a synthetic thread. Only the actual
// recipient of a reverse request may respond. Neither client grants access.
func TestIsolatedQueuedApproval(t *testing.T) {
	args, _ := json.Marshal(object{"reason": "Synthetic request", "permissions": object{"file_system": object{"write": []string{t.TempDir()}}}})
	tool := object{"type": "function_call", "id": "fc_fixture", "call_id": "call_fixture", "name": "request_permissions", "arguments": string(args), "status": "completed"}
	cfg, calls := isolatedResponses(t, nil, tool, false, func(n int32, req *http.Request) object {
		if n == 2 {
			return tool
		}
		if n == 3 {
			checkInteractionOutput(t, req, "request_permissions")
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	thread, err := cfg.Prepare(ctx, "new", "", "回环排队")
	if err != nil {
		t.Fatal(err)
	}
	seed := NewRuntime(cfg, nil)
	_, err = seed.Ask(ctx, thread, "Seed", Options{Settings: Settings{Reviewer: "user", Sandbox: "readOnly"}})
	seed.Close()
	if err != nil {
		t.Fatal(err)
	}
	var writerRequests, queueRequests atomic.Int32
	owner, err := cfg.open(ctx, func(c *connection, f frame) bool {
		if f.Method != "item/permissions/requestApproval" || !validRequestID(f.ID) {
			return false
		}
		writerRequests.Add(1)
		return c.write(ctx, object{"id": f.ID, "result": object{"permissions": object{}, "scope": "turn"}}) == nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if state, err := cfg.resume(ctx, owner.call, thread); err != nil || state != "idle" {
		t.Fatal(state, err)
	}
	var rt *Runtime
	rt = NewRuntime(cfg, func(e Event) {
		if e.Kind != "approval" {
			return
		}
		queueRequests.Add(1)
		if !rt.CanRespondToGroup("test", e.ID) || rt.Respond(ctx, e.ID, "decline", nil) != nil {
			t.Error("unexpected queued request")
		}
	})
	defer rt.Close()
	var ref TurnRef
	result, err := rt.Ask(ctx, thread, "Synthetic queued task", Options{GroupTurn: "test", Interval: 100 * time.Millisecond, Save: func(v TurnRef) error { ref = v; return nil }})
	t.Log("native requests at writer", writerRequests.Load(), "at queued client", queueRequests.Load())
	if err != nil || !ref.Queued || result.TurnID != ref.TurnID || result.Text != "LOCAL_3" || calls.Load() != 3 || writerRequests.Load()+queueRequests.Load() != 1 {
		t.Fatal("queued request or response mismatch", err, calls.Load())
	}
}

func TestIsolatedArchiveRecovery(t *testing.T) {
	cfg, calls := isolatedServer(t, nil)
	cfg.DynamicTools = task.GroupTools()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	id, err := cfg.Prepare(ctx, "new", "", "归档测试")
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{Settings: Settings{Reviewer: "user", Sandbox: "readOnly"}}
	rt := NewRuntime(cfg, nil)
	defer rt.Close()
	if _, err = rt.Ask(ctx, id, "Synthetic seed", opt); err != nil {
		t.Fatal("seed", err)
	}
	rt.Close()
	change := func(method string) {
		t.Helper()
		if err := cfg.withServer(ctx, func(call Call) error {
			return call(ctx, method, object{"threadId": id}, &struct{}{})
		}); err != nil {
			t.Fatal(method, err)
		}
	}
	change("thread/archive")
	blocked := opt
	blocked.Save = func(TurnRef) error { t.Error("archived task was submitted"); return nil }
	const question = "Synthetic queued request"
	if _, err = rt.Ask(ctx, id, question, blocked); !errors.Is(err, ErrArchived) || calls.Load() != 1 {
		t.Fatalf("archive not detected before submit: %v calls=%d", err, calls.Load())
	}
	rt.Close()
	change("thread/unarchive")
	answer, err := rt.Ask(ctx, id, question, opt)
	if err != nil || answer.Text != "LOCAL_2" || calls.Load() != 2 {
		t.Fatalf("resume failed: %v calls=%d", err, calls.Load())
	}
}

func TestIsolatedCopyEmptySource(t *testing.T) {
	cfg, calls := isolatedServer(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	source, err := cfg.Prepare(ctx, "new", "", "空白来源")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DynamicTools = task.GroupTools()
	plan, err := cfg.PlanCopy(ctx, source)
	if err != nil || plan.ImportedTurns() != 0 {
		t.Fatal("expected a readable empty source", err)
	}
	copyID, err := plan.Prepare(ctx, "new", "", "独立副本")
	if err != nil || copyID == source || calls.Load() != 0 {
		t.Fatal("empty copy unexpectedly used the source or model", err)
	}
	rt := NewRuntime(cfg, nil)
	defer rt.Close()
	answer, err := rt.Ask(ctx, copyID, "First question", Options{Settings: Settings{Reviewer: "user", Sandbox: "readOnly"}})
	if err != nil || answer.Text != "LOCAL_1" || calls.Load() != 1 {
		t.Fatal("first question on copy", err)
	}
}
