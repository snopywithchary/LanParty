// Command fakecli implements the App Server subset used by the desktop smoke test.
// It only opens the synthetic fixture next to its own executable. There is no model or network.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type object = map[string]any
type session struct {
	Source, Branch, Cwd, Reply string
}
type fixture struct {
	Tag      string
	Sessions []session
}

type request struct {
	ID     any
	Result json.RawMessage
	Method string
	Params struct {
		CWD          string
		DynamicTools []struct {
			Type, Name  string
			InputSchema struct{ Type string }
		}
		TurnID, ExpectedTurnID, Model, Effort, ApprovalsReviewer string
		SandboxPolicy                                            struct{ Type string }
		ThreadID, ClientUserMessageID                            string
		Input, Items                                             []object
	}
}

func main() {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	dir := filepath.Dir(exe)
	raw, err := os.ReadFile(filepath.Join(dir, "fixture.json"))
	var f fixture
	if err != nil || json.Unmarshal(raw, &f) != nil || f.Tag != "TongpinSmokeFixture-v1" || len(f.Sessions) == 0 {
		fmt.Fprintln(os.Stderr, "Missing synthetic test fixture")
		os.Exit(2)
	}
	command := strings.Join(os.Args[1:], " ")
	// Each probe stays inside its own 12 s communication deadline. Together
	// the two commands exceed the studio's normal 20 s click timeout.
	if command == "--version" || command == "app-server --help" {
		if _, err := os.Stat(filepath.Join(dir, "slow-session-check")); err == nil {
			time.Sleep(10500 * time.Millisecond)
		}
	}
	switch command {
	case "--version":
		fmt.Println("codex-cli 0.180.0")
	case "app-server --help":
		fmt.Println("Usage: codex app-server --stdio")
	case "app-server --stdio", "app-server":
		run(dir, f)
	default:
		os.Exit(2)
	}
}

func run(dir string, f fixture) {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 65536), 4<<20)
	out := json.NewEncoder(os.Stdout)
	var dialog dialog
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			panic(err)
		}
		if req.ID == nil {
			continue
		}
		if dialog.respond(out, req) {
			continue
		}
		result, problem := f.call(dir, req, &dialog)
		response := object{"id": req.ID}
		if problem == nil {
			response["result"] = result
		} else {
			response["error"] = problem
		}
		if err := out.Encode(response); err != nil {
			panic(err)
		}
		dialog.begin(out, dir, f, req, result)
	}
}

func (f fixture) call(dir string, req request, d *dialog) (object, object) {
	p := req.Params
	fail := func(code int, message string) (object, object) { return nil, object{"code": code, "message": message} }
	switch req.Method {
	case "initialize":
		return object{"userAgent": "codex_cli_rs/0.180.0"}, nil
	case "thread/list":
		var data []object
		for _, s := range f.Sessions {
			data = append(data, object{"id": s.Source, "cwd": s.Cwd, "name": "项目需求", "preview": "不应展示的原会话正文"})
		}
		return object{"data": data}, nil
	case "model/list":
		return object{"data": []object{{"model": "fixture", "displayName": "联调模型", "isDefault": true, "supportedReasoningEfforts": []object{{"reasoningEffort": "low"}, {"reasoningEffort": "high"}}}}}, nil
	}
	for i, s := range f.Sessions {
		if p.ThreadID != "" && p.ThreadID == s.Source {
			switch req.Method {
			case "thread/read":
				return object{"thread": object{"id": s.Source, "cwd": s.Cwd}}, nil
			case "thread/turns/list":
				turn := func(id, question, answer string) object {
					return object{"id": id, "status": "completed", "items": []object{
						{"type": "userMessage", "content": []object{{"type": "text", "text": question}}},
						{"type": "commandExecution", "command": "隐藏命令"},
						{"type": "agentMessage", "phase": "final_answer", "text": answer},
					}}
				}
				return object{"data": []object{turn("b", "第二个问题", "第二条答复"), turn("a", "复制 <示例>", "第一条答复")}}, nil
			default:
				return fail(-32602, "source must be read only")
			}
		}
		create := req.Method == "thread/start" && p.ThreadID == "" && strings.EqualFold(filepath.Clean(p.CWD), filepath.Clean(s.Cwd))
		if !create && p.ThreadID != s.Branch {
			continue
		}
		base := filepath.Join(dir, fmt.Sprintf("branch-%d", i))
		thread := func(id string) object {
			return object{"thread": object{"id": id, "cwd": s.Cwd, "status": object{"type": "idle"}}}
		}
		if req.Method == "thread/read" {
			return thread(p.ThreadID), nil
		}
		if create {
			required := map[string]bool{
				"get_group_messages": true, "search_group_history": true, "get_discussion": true,
				"list_attachments": true, "read_attachment": true, "download_attachment": true, "attach_file": true,
			}
			for _, tool := range p.DynamicTools {
				if !required[tool.Name] || tool.Type != "function" || tool.InputSchema.Type != "object" {
					return fail(-32602, "unexpected tool registration")
				}
				delete(required, tool.Name)
			}
			if len(required) != 0 {
				return fail(-32602, "missing group tools")
			}
			if err := os.Mkdir(base, 0700); err != nil {
				return fail(-32602, "duplicate session")
			}
			return thread(s.Branch), nil
		}
		switch req.Method {
		case "thread/inject_items":
			data, err := json.Marshal(p.Items)
			if err != nil || len(p.Items) != 4 || p.Items[0]["role"] != "user" || p.Items[1]["role"] != "assistant" {
				return fail(-32602, "invalid copy items")
			}
			file, err := os.OpenFile(filepath.Join(base, "import.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return fail(-32602, "duplicate import")
			}
			_, err = file.Write(data)
			if file.Close() != nil || err != nil {
				return fail(-32603, "write import")
			}
			return object{}, nil
		case "thread/queue/list":
			return object{"data": []object{}, "nextCursor": nil}, nil
		case "thread/name/set":
			return object{}, nil
		case "thread/resume":
			if _, err := os.Stat(filepath.Join(base, "archived")); err == nil {
				return fail(-32600, "session "+s.Branch+" is archived. Run the unarchive command first.")
			}
			if _, err := os.Stat(filepath.Join(base, "external")); err == nil {
				return fail(-32600, "thread "+s.Branch+" already has an active writer")
			}
			return thread(s.Branch), nil
		case "turn/start", "thread/queue/add", "thread/turns/list", "turn/interrupt", "turn/steer":
			// Each operation uses a fresh CLI process. Keep independent histories across restarts.
			path := filepath.Join(base, "turns.json")
			turns := []object{}
			if raw, err := os.ReadFile(path); err == nil {
				if json.Unmarshal(raw, &turns) != nil {
					return fail(-32603, "bad turn log")
				}
			} else if !os.IsNotExist(err) {
				return fail(-32603, "cannot read log")
			}
			if req.Method == "turn/interrupt" || req.Method == "turn/steer" {
				return d.update(turns, path, req)
			}
			if req.Method == "thread/turns/list" {
				slices.Reverse(turns)
				// Keep the completed turn durable but hide it until the test
				// releases the barrier, including across a Wails restart.
				_, classifier := os.Stat(filepath.Join(base, "hold-group"))
				if _, err := os.Stat(filepath.Join(base, "hold")); (err == nil || d.step != 0 || classifier == nil && len(turns) > 0 && turns[0]["group"] == true) && len(turns) > 0 && turns[0]["status"] != "interrupted" {
					turns[0]["status"] = "inProgress"
					turns[0]["items"] = turns[0]["items"].([]any)[:1]
					if os.WriteFile(filepath.Join(base, "waiting"), nil, 0600) != nil {
						return fail(-32603, "cannot mark held turn")
					}
				}
				return object{"data": turns, "nextCursor": nil}, nil
			}
			if p.ClientUserMessageID == "" || len(p.Input) == 0 {
				return fail(-32602, "missing input")
			}
			if _, err := os.Stat(filepath.Join(base, "quota")); err == nil {
				return fail(-32600, "Usage limit reached synthetic-private-account")
			}
			n := len(turns) + 1
			id := fmt.Sprintf("turn-%d-%d", i, n)
			items := []object{{"type": "userMessage", "clientId": p.ClientUserMessageID, "content": p.Input}}
			if _, err := os.Stat(filepath.Join(base, "interject")); err == nil {
				items = append(items, object{"type": "userMessage", "clientId": "private-interjection"})
			}
			answer := fmt.Sprintf("%s #%d", s.Reply, n)
			prompt, _ := p.Input[0]["text"].(string)
			switch {
			case strings.HasPrefix(prompt, "【同频分组】"):
				answer = "[[1,2]]"
			case strings.HasPrefix(prompt, "[群聊]") && strings.Contains(prompt, "[问题1 source=") && strings.Contains(prompt, "[问题2 source="):
				answer = "合并答复：采样率为 100 MHz，周期为 10 ns。"
			}
			items = append(items, object{"type": "agentMessage", "phase": "final_answer", "text": answer})
			turns = append(turns, object{"method": req.Method, "group": strings.HasPrefix(prompt, "【同频分组】"), "model": p.Model, "effort": p.Effort, "reviewer": p.ApprovalsReviewer, "sandbox": p.SandboxPolicy.Type, "id": id, "status": "completed", "items": items})
			raw, err := json.Marshal(turns)
			if err != nil || os.WriteFile(path, raw, 0600) != nil {
				return fail(-32603, "cannot persist turn")
			}
			if req.Method == "thread/queue/add" {
				return object{"queuedSubmission": object{"id": id, "clientUserMessageId": p.ClientUserMessageID, "input": p.Input}}, nil
			}
			return object{"turn": object{"id": id, "status": "inProgress"}}, nil
		}
	}
	return fail(-32601, "unsupported mock call: "+req.Method)
}
