// Package acp implements a synthetic, file-backed ACP peer for desktop tests.
package acp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type object = map[string]any
type Session struct{ Source, Branch, Cwd, Reply string }
type Fixture struct {
	Tag, Scenario string
	Sessions      []Session
}
type request struct {
	ID     any
	Method string
	Result json.RawMessage
	Params struct {
		SessionID, Cwd string
		Prompt         []struct{ Text string }
		MCPServers     []struct{ ServerID string }
		ConfigOptions  []struct{ ConfigID, Value string }
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

type item struct {
	Text     string   `json:"text"`
	ClientID string   `json:"clientId"`
	Content  []object `json:"content"`
}
type turn struct {
	Status  string `json:"status"`
	Method  string `json:"method"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	Sandbox string `json:"sandbox"`
	Items   []item `json:"items"`
}

func user(s string) item {
	marker, text, _ := strings.Cut(s, "\n")
	return item{ClientID: marker, Content: []object{{"type": "text", "text": text}}}
}
func Run(dir string, f Fixture) {
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	send := func(v object) {
		v["jsonrpc"] = "2.0"
		if err := out.Encode(v); err != nil {
			panic(err)
		}
	}
	var active any
	var path string
	var turns []turn
	config := map[string]string{}
	for {
		var req request
		if in.Decode(&req) != nil {
			return
		}
		p := req.Params
		if req.Method != "" {
			log, err := os.OpenFile(filepath.Join(dir, "trace"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				panic(err)
			}
			fmt.Fprintln(log, req.Method)
			log.Close()
		}
		result := object{}
		var problem object
		session := f.Sessions[0]
		branch := ""
		var rows []object
		for i, s := range f.Sessions {
			b := filepath.Join(dir, fmt.Sprintf("branch-%d", i))
			if s.Source != "" {
				rows = append(rows, object{"sessionId": s.Source, "cwd": s.Cwd, "title": "项目需求"})
			}
			if exists(b) || f.Scenario != "" {
				rows = append(rows, object{"sessionId": s.Branch, "cwd": s.Cwd, "title": "助手", "_meta": air("archived", exists(filepath.Join(b, "archived")) || f.Scenario == "archive")})
			}
			if p.SessionID == s.Source && s.Source != "" || p.SessionID == s.Branch || p.SessionID == "" && strings.EqualFold(p.Cwd, s.Cwd) {
				session = s
				branch = b
			}
		}
		emit := func(kind, mid, text, phase string) {
			send(object{"method": "session/update", "params": object{"sessionId": p.SessionID, "update": object{"sessionUpdate": kind + "_message_chunk", "messageId": mid, "content": object{"type": "text", "text": text}, "_meta": air("phase", phase)}}})
		}
		load := func() {
			path = filepath.Join(branch, "turns.json")
			raw, _ := os.ReadFile(path)
			turns = nil
			_ = json.Unmarshal(raw, &turns)
		}
		save := func() {
			raw, _ := json.Marshal(turns)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				panic(err)
			}
		}
		switch req.Method {
		case "initialize":
			if exists(filepath.Join(dir, "slow-session-check")) {
				time.Sleep(21 * time.Second)
			}
			if f.Scenario == "wrong-id" {
				req.ID = 99
			}
			result = object{"protocolVersion": 1, "agentCapabilities": object{"mcpCapabilities": object{"acp": true}, "sessionCapabilities": object{"list": object{}, "title": object{}, "resume": object{}, "options": object{}, "systemPrompt": object{}}}, "_meta": object{"steering": object{"supported": true}, "sessionRead": object{"supported": true}}}
			if f.Scenario == "unsupported" {
				delete(result, "agentCapabilities")
			}
		case "session/options":
			result["configOptions"] = []object{{"id": "model", "currentValue": "fixture", "options": []object{{"value": "fixture", "name": "联调模型"}}}, {"id": "reasoning_effort", "options": []object{{"value": "low"}, {"value": "high"}}}}
		case "session/list":
			result["sessions"] = rows
		case "session/new", "session/resume":
			if req.Method == "session/resume" && exists(filepath.Join(branch, "writer-busy")) {
				problem = object{"code": -32600, "message": "private", "data": object{"reason": "thread_active_writer"}}
				break
			}
			if branch == "" || p.SessionID == session.Source && p.SessionID != "" {
				panic("wrong scope")
			}
			if exists(filepath.Join(branch, "quota")) {
				problem = object{"code": -32000, "message": "quota exceeded synthetic-private-account"}
				break
			}
			if req.Method == "session/new" {
				if f.Scenario == "stall" {
					time.Sleep(time.Second)
				}
				if os.Mkdir(branch, 0700) != nil {
					panic("duplicate")
				}
			}
			result["sessionId"] = session.Branch
			var options []object
			for _, o := range p.ConfigOptions {
				config[o.ConfigID] = o.Value
				options = append(options, object{"id": o.ConfigID, "currentValue": o.Value})
			}
			if f.Scenario != "mode" {
				result["configOptions"] = options
			}
			if f.Scenario == "late-tools" {
				send(object{"id": req.ID, "result": result})
				time.Sleep(100 * time.Millisecond)
			}
			for _, srv := range p.MCPServers {
				send(object{"id": "tools", "method": "mcp/message", "params": object{"serverId": srv.ServerID, "method": "tools/list"}})
				var reply request
				if in.Decode(&reply) != nil || !strings.Contains(string(reply.Result), "tools") {
					panic("no tools")
				}
			}
			if f.Scenario == "late-tools" {
				continue
			}
		case "session/set_title":
		case "_session/read":
			if p.SessionID == session.Source {
				emit("user", "u1", "复制 <示例>", "")
				emit("agent", "a1", "第一条答复", "final_answer")
				emit("user", "u2", "第二个问题", "")
				emit("agent", "a2", "第二条答复", "final_answer")
			} else {
				load()
				for i, t := range turns {
					for j, it := range t.Items {
						key := fmt.Sprintf("%d-%d", i, j)
						if it.ClientID != "" {
							emit("user", key, it.ClientID+"\n"+it.Content[0]["text"].(string), "")
						} else {
							emit("agent", key, it.Text, "final_answer")
						}
					}
				}
			}
		case "session/prompt":
			load()
			n := len(turns) + 1
			msg := user(p.Prompt[0].Text)
			text := msg.Content[0]["text"].(string)
			answer := fmt.Sprintf("%s #%d", session.Reply, n)
			hold := "hold"
			if strings.HasPrefix(text, "【同频分组】") {
				answer = "[[1,2]]"
				hold = "hold-group"
			} else if strings.Contains(text, "[问题2 source=") {
				answer = "合并答复：采样率为 100 MHz，周期为 10 ns。"
			}
			turns = append(turns, turn{"completed", req.Method, config["model"], config["reasoning_effort"], config["mode"], []item{msg, {Text: answer}}})
			save()
			if exists(filepath.Join(branch, "interject")) {
				turns[len(turns)-1].Items = []item{msg, user("foreign\nprivate input"), {Text: answer}}
				save()
			}
			if f.Scenario == "empty" {
				turns[len(turns)-1].Items = []item{msg}
				save()
			}
			if f.Scenario == "disconnect" {
				return
			}
			if f.Scenario == "permission" || exists(filepath.Join(branch, "interactive")) {
				active = req.ID
				emit("agent", "intro", "等待本机确认，另一助手可继续工作。", "commentary")
				send(object{"method": "session/request_permission", "id": 700, "params": object{"sessionId": p.SessionID, "toolCall": object{"title": "模拟读取项目文件"}, "options": []object{{"kind": "allow_once", "optionId": "yes"}, {"kind": "reject_once", "optionId": "no"}}}})
				continue
			}
			if exists(filepath.Join(branch, hold)) {
				if err := os.WriteFile(filepath.Join(branch, "waiting"), nil, 0600); err != nil {
					panic(err)
				}
			}
			for exists(filepath.Join(branch, hold)) {
				time.Sleep(50 * time.Millisecond)
			}
			if f.Scenario != "empty" {
				emit("agent", "a", answer, "final_answer")
			}
			result["stopReason"] = "end_turn"
		case "_session/steering":
			last := &turns[len(turns)-1]
			a := last.Items[len(last.Items)-1]
			last.Items = append(last.Items[:len(last.Items)-1], user(p.Prompt[0].Text), a)
			save()
			result["outcome"] = "injected"
		case "session/cancel":
			if len(turns) > 0 {
				turns[len(turns)-1].Status = "interrupted"
				save()
			}
			return
		case "":
			if active == nil || !strings.Contains(string(req.Result), "yes") {
				return
			}
			req.ID = active
			active = nil
			p.SessionID = session.Branch
			_ = os.WriteFile(filepath.Join(filepath.Dir(path), "response-1.json"), req.Result, 0600)
			last := turns[len(turns)-1].Items
			emit("agent", "done", last[len(last)-1].Text, "final_answer")
			result["stopReason"] = "end_turn"
		case "probe/slow":
			time.Sleep(180 * time.Millisecond)
		default:
			problem = object{"code": -32601, "message": "unknown"}
		}
		if problem != nil {
			send(object{"id": req.ID, "error": problem})
		} else {
			send(object{"id": req.ID, "result": result})
		}
	}
}
func air(key string, v any) object { return object{"jetbrains": object{"air": object{key: v}}} }
