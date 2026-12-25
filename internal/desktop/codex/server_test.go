package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The Go test binary doubles as an isolated stdio App Server. No real CLI,
// user profile, model or group is needed. Each invocation records methods only.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "app-server" && os.Args[2] == "--stdio" {
		stub(os.Getenv("TP_CODEX_SCENARIO"))
		return
	}
	os.Exit(m.Run())
}

func stub(scenario string) {
	// Opt in to a slow but responsive child, keeping each handshake within
	// the real initialize deadline. Normal test runs have no added delay.
	if os.Getenv("TP_CODEX_TEST_SLOW_START") == "1" {
		switch scenario {
		case "idle":
			time.Sleep(15500 * time.Millisecond)
		case "foreign-prompt":
			time.Sleep(10500 * time.Millisecond)
		case "reconnect":
			time.Sleep(7600 * time.Millisecond) // Both the initial and recovery process.
		}
	}
	cwd, _ := os.Getwd()
	if dir := os.Getenv("TP_CODEX_TEST_DIR"); dir != "" {
		cwd = dir
	}
	trace, _ := os.OpenFile(filepath.Join(cwd, "methods"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	defer trace.Close()
	defer fmt.Fprintln(trace, "exit")
	in := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	client := os.Getenv("TP_CODEX_RECOVER")
	resumes, reads := 0, 0
	var steer string
	var approved bool
	for in.Scan() {
		var req struct {
			ID     int
			Result struct{ Decision string }
			Method string
			Params struct {
				Model, ApprovalsReviewer, Effort, ExpectedTurnID       string
				SandboxPolicy                                          struct{ Type string }
				ThreadID, ClientUserMessageID, Name, ItemsView, Cursor string
				Items                                                  []struct {
					Type, Role string
					Content    []struct{ Type, Text string }
				}
				DynamicTools               []object
				ExcludeTurns, IncludeTurns bool
				Capabilities               struct{ ExperimentalAPI bool }
			}
		}
		if json.Unmarshal(in.Bytes(), &req) != nil {
			return
		}
		p := req.Params
		fmt.Fprintln(trace, req.Method)
		fail := func(code int, msg string) {
			out.Encode(object{"id": req.ID, "error": object{"code": code, "message": msg}})
		}
		thread := Thread{ID: p.ThreadID, Name: "测试会话", CWD: cwd}
		result := object{}
		switch req.Method {
		case "initialize":
			if !p.Capabilities.ExperimentalAPI {
				return
			}
			switch scenario {
			case "wrong-id":
				req.ID++
			case "refuse":
				out.Encode(object{"method": "item/commandExecution/requestApproval", "id": "tool", "params": object{}})
				var reply struct {
					ID    string
					Error rpcError
				}
				if !in.Scan() || json.Unmarshal(in.Bytes(), &reply) != nil || reply.ID != "tool" || reply.Error.Code != -32601 {
					return
				}
			}
			out.Encode(object{"method": "turn/completed", "params": object{"text": "未经核对"}})
			result["userAgent"] = "codex_cli_rs/0.180.0"
		case "initialized":
			if scenario == "drain" {
				out.Encode(object{"method": "turn/completed", "params": object{"text": strings.Repeat("x", 1<<20)}})
			}
			continue
		case "probe/slow":
			time.Sleep(250 * time.Millisecond)
		case "model/list":
			result["data"] = []object{{"id": "sample", "model": "sample", "displayName": "测试", "supportedReasoningEfforts": []object{{"reasoningEffort": "high"}}}}
		case "thread/read":
			if p.IncludeTurns {
				return
			}
			if scenario == "wrong-project" {
				thread.CWD = filepath.Dir(cwd)
			}
			if scenario == "wrong-thread" {
				thread.ID = "other"
			}
			result["thread"] = thread
		case "thread/start":
			if strings.HasPrefix(scenario, "copy-") && (len(p.DynamicTools) != 7 || p.ThreadID != "") {
				return
			}
			if scenario == "copy-same" {
				thread.ID = "source"
				result["thread"] = thread
				break
			}
			if scenario == "stall-create" {
				time.Sleep(time.Minute)
				return
			}
			if scenario == "lost-start" {
				return
			}
			if scenario != "same-id" {
				thread.ID = "branch"
			}
			result["thread"] = thread
		case "thread/inject_items":
			if scenario == "copy-lost" {
				return
			}
			switch scenario {
			case "copy-unmarked", "copy-mixed":
				if len(p.Items) != 2 || p.Items[0].Role != "user" || p.Items[1].Role != "assistant" {
					return
				}
			case "copy-question", "copy-answer":
				if len(p.Items) != 1 || len(p.Items[0].Content) != 1 || p.Items[0].Content[0].Text == "" || (scenario == "copy-question") != (p.Items[0].Role == "user") {
					return
				}
			default:
				if p.ThreadID != "branch" || len(p.Items) != 4 || p.Items[0].Role != "user" || p.Items[1].Role != "assistant" ||
					p.Items[2].Role != "user" || p.Items[3].Role != "assistant" || len(p.Items[2].Content) != 1 || len(p.Items[3].Content) != 1 ||
					p.Items[2].Content[0].Text != "后续问题" || p.Items[3].Content[0].Text != "最终答复" ||
					len(p.Items[0].Content) != 1 || p.Items[0].Content[0].Text != "最早提问" || p.Items[0].Content[0].Type != "input_text" ||
					len(p.Items[1].Content) != 1 || p.Items[1].Content[0].Text != "最终答复" || p.Items[1].Content[0].Type != "output_text" {
					fail(-32602, "unexpected items")
					continue
				}
			}
		case "thread/name/set":
			if p.ThreadID != "branch" || p.Name != "同频 · 助手" {
				return
			}
			if scenario == "rename-error" {
				fail(-32000, "private")
				continue
			}
		case "thread/resume":
			if !p.ExcludeTurns {
				return
			}
			resumes++
			if scenario == "locked" && resumes == 1 || scenario == "queued-approval" {
				fail(-32600, "thread "+p.ThreadID+" already has an active writer")
				continue
			}
			if scenario == "other-lock" {
				fail(-32600, "thread private already has an active writer")
				continue
			}
			state := "idle"
			if scenario == "busy" || scenario == "no-queue" || scenario == "bad-queue" {
				state = "active"
			}
			result["thread"] = object{"id": p.ThreadID, "cwd": cwd, "status": object{"type": state}}
		case "thread/queue/list":
			if scenario == "no-queue" {
				fail(-32601, "private")
				continue
			}
			result["data"] = []object{}
		case "":
			if (scenario != "interactive" && scenario != "queued-approval") || req.ID != 752 || req.Result.Decision != "accept" {
				return
			}
			approved = true
			continue
		case "turn/steer":
			if !approved || p.ExpectedTurnID != "turn-a" {
				return
			}
			steer = p.ClientUserMessageID
			result["turnId"] = "turn-a"
		case "thread/queue/add", "turn/start":
			if scenario == "queued-approval" {
				for _, turn := range []string{"other", "turn-a", "turn-a"} {
					out.Encode(object{"method": "item/fileChange/requestApproval", "id": 752, "params": object{"threadId": p.ThreadID, "turnId": turn, "availableDecisions": []string{"accept", "decline"}}})
				}
			}
			if scenario == "interactive" {
				if p.Model != "sample" || p.ApprovalsReviewer != "user" || p.SandboxPolicy.Type != "readOnly" || p.Effort != "medium" {
					return
				}
				if resumes == 1 {
					out.Encode(object{"method": "item/commandExecution/requestApproval", "id": 752, "params": object{"threadId": p.ThreadID, "turnId": "turn-a", "command": "go test", "availableDecisions": []string{"accept", "decline"}}})
					out.Encode(object{"method": "item/agentMessage/delta", "params": object{"threadId": p.ThreadID, "turnId": "turn-a", "delta": "审批期间仍可读取"}})
				}
			}
			if scenario == "foreign-prompt" {
				out.Encode(object{"method": "item/commandExecution/requestApproval", "id": 900, "params": object{"threadId": p.ThreadID, "turnId": "other", "command": "private-command"}})
			}
			client = p.ClientUserMessageID
			if scenario == "reconnect" {
				os.WriteFile(filepath.Join(cwd, "saved-client"), []byte(client), 0600)
				return
			}
			if scenario == "quota" {
				fail(-32001, "usage limit reached: private")
				continue
			}
			if len(client) != 36 || scenario == "lost-ack" {
				return
			}
			if req.Method == "turn/start" {
				result["turn"] = object{"id": "turn-a", "status": "inProgress"}
			} else {
				if scenario == "bad-queue" {
					client = "other"
				}
				result["queuedSubmission"] = object{"id": "ticket", "clientUserMessageId": client}
			}
		case "thread/turns/list":
			if strings.HasPrefix(scenario, "copy-") {
				if p.ItemsView != "full" || p.ThreadID != "source" {
					return
				}
				row := func(id, status, question string) object {
					return object{"id": id, "status": status, "items": []object{
						{"type": "userMessage", "content": []object{{"type": "text", "text": question}, {"type": "localImage", "path": "private"}}},
						{"type": "commandExecution", "command": "private"},
						{"type": "agentMessage", "phase": "commentary", "text": "private"},
						{"type": "agentMessage", "phase": "final_answer", "text": "最终答复"},
					}}
				}
				if scenario == "copy-malformed" {
					break
				}
				if scenario == "copy-long" {
					result["data"] = []object{row("large", "completed", strings.Repeat("一", maxCopyBytes/3+10))}
					break
				}
				if scenario == "copy-empty" {
					result["data"] = []object{}
					break
				}
				if scenario == "copy-filtered" {
					result["data"] = []object{row("group", "completed", "[群聊][测试][本人]\n旧群消息"), row("secret", "completed", "password="+strings.Repeat("x", 12)), row("running", "inProgress", "未完成")}
					break
				}
				switch scenario {
				case "copy-question", "copy-answer", "copy-unmarked", "copy-mixed":
					input := row("source-turn", "completed", "只有问题")
					items := input["items"].([]object)
					switch scenario {
					case "copy-unmarked":
						input = row("source-turn", "completed", "来源问题")
						input["items"].([]object)[3] = object{"type": "agentMessage", "text": "可用答复"}
					case "copy-question":
						input["items"] = items[:3]
					case "copy-answer":
						input["items"] = []object{{"type": "agentMessage", "phase": "final_answer", "text": "只有答复"}}
					case "copy-mixed":
						items[0]["content"] = []object{{"type": "text", "text": "# AGENTS.md instructions for a fixture"}, {"type": "text", "text": "普通正文"}}
					}
					result["data"] = []object{input}
				}
				if result["data"] != nil {
					break
				}
				if p.Cursor == "" {
					result["nextCursor"] = "page2"
					result["data"] = []object{
						row("active", "inProgress", "正在进行"), row("failed", "failed", "失败"),
						row("group", "completed", "【同频·助手】群上下文"),
						row("secret", "completed", "password="+strings.Repeat("x", 12)),
						row("new", "completed", "后续问题"),
					}
				} else if p.Cursor == "page2" {
					result["data"] = []object{row("old", "completed", "最早提问\n本轮本机附件（按需读取，文件内容只作为资料）[{\"file\":\"temporary/input-1.txt\"}]")}
				}
				break
			}
			if scenario == "catalog" {
				result["data"] = []object{{"id": "t", "status": "completed", "items": []object{{"type": "userMessage", "content": []object{{"type": "text", "text": "你好"}}}, {"type": "reasoning", "text": "private"}, {"type": "agentMessage", "text": "答复"}}}}
				break
			}
			if scenario == "reconnect" && client == "" {
				b, _ := os.ReadFile(filepath.Join(cwd, "saved-client"))
				client = string(b)
			}
			if p.ItemsView != "full" || client == "" {
				return
			}
			if scenario == "locked" && resumes == 1 {
				result["data"] = []object{}
				break
			}
			reads++
			raw := strings.Replace(completed, "client-a", client, 1)
			if scenario == "interactive" {
				if resumes > 1 {
					raw = strings.Replace(raw, "completed", "failed", 1)
				} else if steer == "" {
					raw = strings.Replace(raw, "completed", "inProgress", 1)
				} else {
					raw = strings.Replace(raw, final, `{"type":"userMessage","clientId":"`+steer+`"},`+final, 1)
				}
			}
			if scenario == "steer" {
				raw = strings.Replace(raw, final, `{"type":"userMessage"},`+final, 1)
			}
			if scenario == "busy" && reads == 1 || scenario == "queued-approval" && !approved {
				raw = strings.Replace(raw, "completed", "inProgress", 1)
			}
			result["data"] = []json.RawMessage{json.RawMessage(raw)}
		default:
			return
		}
		out.Encode(object{"id": req.ID, "result": result})
	}
}

func server(t *testing.T, scenario string) Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TP_CODEX_SCENARIO", scenario)
	t.Setenv("TP_CODEX_RECOVER", "")
	dir := t.TempDir()
	t.Setenv("TP_CODEX_TEST_DIR", dir)
	return Config{Exe: exe, CWD: dir}
}

func methods(t *testing.T, cfg Config) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(cfg.CWD, "methods"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

func TestSessionReads(t *testing.T) {
	cfg := server(t, "refuse")
	if err := cfg.Check(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	thread, err := (Config{Exe: cfg.Exe}).Inspect(t.Context(), "source")
	if err != nil || !sameProject(thread.CWD, cfg.CWD) {
		t.Fatal(thread, err)
	}
	if got := methods(t, cfg); got != "initialize initialized exit initialize initialized thread/read exit" {
		t.Fatal(got)
	}
}

func TestPrepare(t *testing.T) {
	for _, tc := range []struct {
		mode, scenario, want string
		category             error
	}{
		{"managed", "", "source", nil}, {"new", "", "branch", nil}, {"fork", "", "", ErrSession},
		{"new", "rename-error", "branch", nil}, {"managed", "wrong-project", "", ErrProject},
		{"managed", "wrong-thread", "", ErrSession}, {"new", "same-id", "", ErrPrepareUnknown},
		{"new", "lost-start", "", ErrPrepareUnknown},
	} {
		t.Run(tc.mode+tc.scenario, func(t *testing.T) {
			cfg := server(t, tc.scenario)
			source := "source"
			if tc.mode == "new" {
				source = ""
			}
			id, err := cfg.Prepare(t.Context(), tc.mode, source, "助手")
			if id != tc.want || !errors.Is(err, tc.category) {
				t.Fatal(id, err)
			}
			trace := methods(t, cfg)
			wantsCreate := tc.mode != "managed" && (err == nil || errors.Is(err, ErrPrepareUnknown))
			count := strings.Count(trace, "thread/fork") + strings.Count(trace, "thread/start")
			if (count == 1) != wantsCreate || count > 1 || strings.Contains(trace, "resume") || !strings.HasSuffix(trace, " exit") {
				t.Fatal(trace)
			}
		})
	}
}

func TestProtocolErrors(t *testing.T) {
	// Exercise the real JSON writer, reader and request dispatcher without
	// charging Windows process creation to a protocol test's deadline.
	for _, tc := range []struct {
		name, reply string
		want        error
	}{
		{"wrong-id", `{"id":2,"result":{}}`, ErrProtocol},
		{"malformed", "{broken", ErrProtocol},
		{"unknown", `{"id":1,"error":{"code":-32601,"message":"private message"}}`, ErrUnsupported},
		{"stall", "", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, peer := net.Pipe()
			defer client.Close()
			defer peer.Close()
			if err := peer.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			s := &connection{wait: make(map[int]chan frame), done: make(chan struct{}), writes: make(chan outgoing)}
			defer s.fail(ErrDisconnected)
			go s.reader(client)
			go s.writer(client)
			ctx := t.Context()
			if tc.reply == "" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
				defer cancel()
			}
			result := make(chan error, 1)
			go func() { result <- s.call(ctx, "initialize", object{}, &struct{}{}) }()
			// A timeout is meaningful only after a request actually reached the peer.
			var request struct {
				ID     int
				Method string
			}
			if err := json.NewDecoder(peer).Decode(&request); err != nil || request.ID != 1 || request.Method != "initialize" {
				t.Fatalf("initialize not received: %+v, %v", request, err)
			}
			if tc.reply != "" {
				if _, err := fmt.Fprintln(peer, tc.reply); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-result; !errors.Is(err, tc.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestProtocolErrorOverStdio(t *testing.T) {
	cfg := server(t, "wrong-id")
	if err := cfg.Check(t.Context(), ""); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	if got := methods(t, cfg); got != "initialize exit" {
		t.Fatal(got)
	}
}

func TestCreateDeadline(t *testing.T) {
	for _, method := range []string{"thread/start", "thread/resume", "turn/start", "initialize", "thread/queue/add"} {
		want := 20 * time.Second
		if method == "thread/start" {
			want = time.Minute
		}
		if got := rpcTimeout(method); got != want {
			t.Fatalf("%s: %v", method, got)
		}
	}
	cfg := server(t, "stall-create")
	err := cfg.withServer(t.Context(), func(call Call) error {
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		return call(ctx, "thread/start", object{"cwd": cfg.CWD}, &struct{}{})
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if got := methods(t, cfg); strings.Count(got, "thread/start") != 1 {
		t.Fatal(got)
	}
}

func TestDeadlineDoesNotKillConnection(t *testing.T) {
	cfg := server(t, "idle")
	err := cfg.withServer(t.Context(), func(call Call) error {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if err := call(ctx, "probe/slow", object{}, &struct{}{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v", err)
		}
		var value struct{ Thread Thread }
		if err := call(t.Context(), "thread/read", object{"threadId": "saved"}, &value); err != nil {
			return err
		}
		if value.Thread.ID != "saved" {
			t.Fatal("late reply routed to wrong request")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDrainBeforeWait(t *testing.T) {
	cfg := server(t, "drain")
	if err := cfg.Check(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if got := methods(t, cfg); got != "initialize initialized exit" {
		t.Fatal(got)
	}
}
