package codex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tongpin.local/lan/internal/desktop/cli"
	"tongpin.local/lan/internal/version"
)

type Adapter struct {
	Bundled bool
	Path    string
	Args    []string
}

var ErrACP = errors.New("未找到可用的 ACP 适配器，请修复桌面安装、完整解压免安装包或在助手设置指定程序。")
var ErrACPCapability = errors.New("ACP 未确认所需的会话、工具或沙箱能力，已停止投递。")

// Only local settings and the installed application may select an executable.
// Never resolve an adapter from an untrusted project's working directory.
func ResolveAdapter(path string) (*Adapter, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, ErrACP
	}
	return resolveAdapterAt(filepath.Dir(exe), path)
}

// A partial private runtime must not silently switch to a different installation.
func resolveAdapterAt(base, path string) (*Adapter, error) {
	private := filepath.Join(base, "acp")
	node := filepath.Join(private, "node.exe")
	entry := filepath.Join(private, "codex-acp.mjs")
	if path == "" || strings.EqualFold(path, entry) {
		if _, err := os.Lstat(private); !os.IsNotExist(err) {
			if err != nil || !cli.TrustedProgram("", node) || !cli.TrustedProgram("", entry) {
				return nil, ErrACP
			}
			return &Adapter{Path: node, Args: []string{entry}, Bundled: true}, nil
		}
	}
	if path == "" {
		if native, err := exec.LookPath(filepath.Join(base, "codex-acp")); err == nil {
			path = native
		} else if native, err := exec.LookPath("codex-acp"); err == nil && strings.EqualFold(filepath.Ext(native), ".exe") {
			path = native
		} else {
			path = filepath.Join(base, "node_modules", "@agentclientprotocol", "codex-acp", "dist", "index.js")
			if _, err := os.Stat(path); err != nil {
				if bin, err := exec.LookPath("codex-acp"); err == nil {
					path = filepath.Join(filepath.Dir(bin), "node_modules", "@agentclientprotocol", "codex-acp", "dist", "index.js")
				}
			}
		}
	}
	if !filepath.IsAbs(path) {
		return nil, ErrACP
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return nil, ErrACP
	}
	if strings.EqualFold(filepath.Ext(path), ".js") || strings.EqualFold(filepath.Ext(path), ".mjs") {
		if cli.TrustedProgram("", node) {
			return &Adapter{Path: node, Args: []string{path}}, nil
		}
		node, err := exec.LookPath("node")
		if err != nil || !filepath.IsAbs(node) {
			return nil, ErrACP
		}
		node, err = filepath.EvalSymlinks(node)
		if err != nil {
			return nil, ErrACP
		}
		return &Adapter{Path: node, Args: []string{path}}, nil
	}
	return &Adapter{Path: path}, nil
}

type acpSession struct {
	replay     *transcript
	cfg        Config
	id, server string
	live       bool
	caps       struct {
		ProtocolVersion   int
		AgentCapabilities struct {
			LoadSession         bool
			MCPCapabilities     struct{ ACP bool }
			SessionCapabilities struct{ List, Resume, Options, SystemPrompt, Title *struct{} }
		}
		Meta struct {
			airMeta
			Steering, SessionRead struct{ Supported bool }
		} `json:"_meta"`
	}
	mu         sync.Mutex
	workers    sync.WaitGroup
	runtime    *Runtime
	opts       Options
	ctx        context.Context
	text       strings.Builder
	message    string
	displays   map[string]*toolDisplay
	tools      map[string]string
	order      []string
	unsafe     bool
	steering   bool
	consumed   map[string]bool
	toolLock   sync.Mutex
	registered chan struct{}
}

func (a *acpSession) open(ctx context.Context) (*connection, error) {
	ad := a.cfg.ACP
	if ad == nil || !filepath.IsAbs(ad.Path) {
		return nil, ErrACP
	}
	if !cli.TrustedProgram(a.cfg.CWD, ad.Path) || len(ad.Args) > 0 && !cli.TrustedProgram(a.cfg.CWD, ad.Args[0]) {
		return nil, ErrACP
	}
	cmd := exec.Command(ad.Path, ad.Args...)
	if ad.Bundled {
		if a.cfg.Exe == "" {
			return nil, errors.New("内置 ACP 需要本机 Codex，请检查 Codex Desktop 或指定 codex.exe。")
		}
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
			name, _, _ := strings.Cut(kv, "=")
			return strings.EqualFold(name, "NODE_OPTIONS") || strings.EqualFold(name, "NODE_PATH") || strings.EqualFold(name, "CODEX_PATH")
		})
	}
	if a.cfg.Exe != "" {
		if !cli.TrustedProgram(a.cfg.CWD, a.cfg.Exe) {
			return nil, ErrACP
		}
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, "CODEX_PATH="+a.cfg.Exe)
	}
	a.server = rand.Text()
	a.registered = make(chan struct{}, 1)
	c, err := a.cfg.launch(cmd, a.handle)
	if err != nil {
		return nil, err
	}
	// Request codex-acp's optional session index and message phase metadata.
	air := object{"version": 1, "capabilities": []string{"sessionIndex", "sessionBatchGet", "reasoningEfforts", "modelReasoningEfforts"}}
	err = c.call(ctx, "initialize", object{
		"protocolVersion":    1,
		"clientInfo":         object{"name": "tongpin", "version": version.Number},
		"clientCapabilities": object{"_meta": object{"jetbrains": object{"air": air}, "terminal_output_delta": true}},
	}, &a.caps)
	caps := a.caps.AgentCapabilities
	session := caps.SessionCapabilities
	if err == nil && (a.caps.ProtocolVersion != 1 || !a.caps.Meta.SessionRead.Supported ||
		session.List == nil || session.Title == nil || session.Options == nil || session.SystemPrompt == nil ||
		session.Resume == nil && !caps.LoadSession || len(a.cfg.GroupTools) > 0 && !caps.MCPCapabilities.ACP) {
		err = ErrACPCapability
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
func (cfg Config) CheckACP(ctx context.Context) error {
	a := acpSession{cfg: cfg}
	c, err := a.open(ctx)
	if err == nil {
		c.Close()
	}
	return err
}
func (cfg Config) newACP(ctx context.Context, name string) (string, error) {
	a := acpSession{cfg: cfg, opts: Options{Settings: Settings{Sandbox: "readOnly"}}}
	c, err := a.open(ctx)
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err = a.setup(ctx, c, ""); err != nil {
		if a.id != "" || errors.Is(err, ErrDisconnected) || errors.Is(err, ErrTimeout) || ctx.Err() != nil {
			return a.id, errors.Join(ErrPrepareUnknown, err)
		}
		return "", err
	}
	if name == "" {
		name = "项目助手"
	}
	if err = c.call(ctx, "session/set_title", object{"sessionId": a.id, "title": "同频 · " + name}, &struct{}{}); err != nil {
		return a.id, errors.Join(ErrPrepareUnknown, err)
	}
	return a.id, nil
}
func (a *acpSession) setup(ctx context.Context, c *connection, id string) error {
	s := a.opts.Settings
	if !s.Valid() || !filepath.IsAbs(a.cfg.CWD) {
		return ErrProject
	}
	mode := "read-only"
	if s.Sandbox == "workspaceWrite" {
		mode = "workspace-write"
		if s.Reviewer == "auto_review" {
			mode = "agent"
		}
	}
	options := []object{}
	for _, kv := range [][2]string{{"model", s.Model}, {"reasoning_effort", s.Effort}, {"mode", mode}} {
		if kv[1] != "" {
			options = append(options, object{"type": "id", "configId": kv[0], "value": kv[1]})
		}
	}
	servers := []object{}
	if len(a.cfg.GroupTools) > 0 && (id == "" || a.opts.Tool != nil) {
		servers = append(servers, object{"type": "acp", "name": "tongpin", "serverId": a.server})
	}
	params := object{"cwd": a.cfg.CWD, "mcpServers": servers, "configOptions": options}
	instructions := a.opts.DeveloperInstructions
	if instructions == "" {
		instructions = a.cfg.DeveloperInstructions
	}
	if instructions != "" {
		params["systemPrompt"] = object{"mode": "append", "content": acpText(instructions)}
	}
	method := "session/new"
	if id != "" {
		method = "session/resume"
		if a.caps.AgentCapabilities.SessionCapabilities.Resume == nil {
			method = "session/load"
		}
		params["sessionId"] = id
	}
	var result struct {
		SessionID     string
		ConfigOptions []struct {
			ID           string
			CurrentValue any
		}
	}
	err := c.call(ctx, method, params, &result)
	// Only retry opening an existing thread. No prompt has been checkpointed or sent yet.
	if id != "" && errors.Is(err, ErrWriterBusy) {
		if err := waitForWriterRelease(ctx, id); err != nil {
			return err
		}
		err = c.call(ctx, method, params, &result)
	}
	if err != nil {
		return err
	}
	if id == "" {
		id = result.SessionID
	}
	if id == "" || result.SessionID != "" && result.SessionID != id {
		return ErrMismatch
	}
	c.writerID = id
	a.mu.Lock()
	a.id = id
	a.mu.Unlock()
	for _, want := range options {
		if !slices.ContainsFunc(result.ConfigOptions, func(v struct {
			ID           string
			CurrentValue any
		}) bool {
			return v.ID == want["configId"] && v.CurrentValue == want["value"]
		}) {
			return errors.Join(ErrACPCapability, errors.New("会话选项未生效："+want["configId"].(string)))
		}
	}
	// The adapter may finish session setup before requesting tools/list.
	// Wait for our response to be written, with no session lock held.
	if len(servers) > 0 {
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-a.registered:
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return c.err
		case <-timer.C:
			return errors.Join(ErrACPCapability, errors.New("群工具未完成注册。"))
		}
	}
	return nil
}
func acpMarker(id string) string { return "[同频输入 " + id + "]\n" }

// Recovery is read-only. A missing marker must never trigger another prompt.
func (r *Runtime) verifyACP(ctx context.Context, ref TurnRef, completedWithFiles bool) (Answer, error) {
	if !strings.HasPrefix(ref.TurnID, "acp-") || ref.ClientID == "" {
		return Answer{}, ErrUnconfirmed
	}
	list, err := r.cfg.read(ctx, ref.ThreadID)
	if err != nil {
		return Answer{}, err
	}
	return matchAnswer(list, ref, completedWithFiles)
}
func matchAnswer(list []record, ref TurnRef, completedWithFiles bool) (Answer, error) {
	ids := append([]string{ref.ClientID}, ref.InputIDs...)
	n := 0
	var answer Answer
	for _, m := range list {
		if m.Kind == "user" {
			if n == 0 && !strings.HasPrefix(m.Text, acpMarker(ids[0])) {
				continue
			}
			if answer.TurnID != "" {
				return Answer{}, ErrMismatch
			}
			if n >= len(ids) || !strings.HasPrefix(m.Text, acpMarker(ids[n])) {
				return Answer{}, ErrMismatch
			}
			n++
			continue
		}
		if n == 0 || m.Kind != "answer" || m.Phase != "final_answer" {
			continue
		}
		if n != len(ids) || answer.TurnID != "" {
			return Answer{}, ErrMismatch
		}
		answer = Answer{TurnID: ref.TurnID, Text: strings.TrimSpace(m.Text)}
	}
	if answer.Text == "" {
		if completedWithFiles && n == len(ids) {
			return Answer{TurnID: ref.TurnID, AttachmentsOnly: true}, nil
		}
		return Answer{}, ErrUnconfirmed
	}
	return answer, nil
}
func acpText(text string) []object { return []object{{"type": "text", "text": text}} }

func (r *Runtime) askACP(ctx context.Context, id, text string, o Options) (Answer, error) {
	if o.Previous != nil {
		if o.Previous.ThreadID != id {
			return Answer{}, ErrMismatch
		}
		return r.verifyACP(ctx, *o.Previous, false)
	}
	if id == "" || strings.TrimSpace(text) == "" {
		return Answer{}, ErrSession
	}
	ctx, cancel := context.WithCancel(ctx)
	a := &acpSession{cfg: r.cfg, runtime: r, ctx: ctx, opts: o, tools: map[string]string{}}
	defer func() { cancel(); a.workers.Wait() }()
	c, err := a.open(ctx)
	if err != nil {
		return Answer{}, err
	}
	defer c.Close()
	if r.cfg.ManagedID != "" && r.cfg.ManagedID != id {
		return Answer{}, ErrMismatch
	}
	if _, err = a.inspect(ctx, c, id); err != nil {
		return Answer{}, err
	}
	if err = a.setup(ctx, c, id); err != nil {
		return Answer{}, err
	}
	ref := TurnRef{ThreadID: id, ClientID: clientID(), TurnID: "acp-" + rand.Text(), StartedAt: time.Now()}
	if err = o.save(ref); err != nil {
		return Answer{}, err
	}
	op := &operation{thread: id, turn: ref.TurnID, direct: true, groupTurn: o.GroupTurn, done: make(chan struct{}), actions: make(chan control), requests: map[string]string{}, prompts: map[string]interaction{}}
	r.mu.Lock()
	r.conn = c
	r.op = op
	r.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.live = false
		a.mu.Unlock()
		r.mu.Lock()
		r.op = nil
		r.conn = nil
		close(op.done)
		pending := op.prompts
		r.mu.Unlock()
		for key := range pending {
			r.emit(Event{Kind: "resolved", ID: key})
		}
	}()
	a.mu.Lock()
	a.live = true
	a.mu.Unlock()
	o.mode("direct")
	var result struct{ StopReason string }
	done := make(chan error, 1)
	go func() {
		done <- c.call(ctx, "session/prompt", object{"sessionId": id, "prompt": acpText(acpMarker(ref.ClientID) + text)}, &result)
	}()
	for {
		select {
		case <-ctx.Done():
			return Answer{}, ctx.Err()
		case action := <-op.actions:
			if action.stop {
				err = c.write(action.ctx, object{"method": "session/cancel", "params": object{"sessionId": id}})
				action.result <- err
				if err == nil {
					return Answer{}, ErrInterrupted
				}
				continue
			}
			if !a.caps.Meta.Steering.Supported {
				action.result <- ErrInactive
				continue
			}
			input := clientID()
			if action.prepare != nil {
				if err := action.prepare(input); err != nil {
					action.result <- err
					continue
				}
			}
			var state struct{ Outcome string }
			a.mu.Lock()
			a.steering = true
			a.mu.Unlock()
			err = c.call(action.ctx, "_session/steering", object{"sessionId": id, "prompt": acpText(acpMarker(input) + action.text), "_meta": object{"steering": object{"idleBehavior": "promptRequired"}}}, &state)
			a.mu.Lock()
			a.steering = false
			a.mu.Unlock()
			if err == nil && state.Outcome == "promptRequired" {
				action.result <- ErrInactive
				continue
			}
			ref.InputIDs = append(ref.InputIDs, input)
			saveErr := o.save(ref)
			if saveErr != nil || err != nil || state.Outcome != "injected" {
				action.result <- ErrUnconfirmed
				return Answer{}, ErrUnconfirmed
			}
			action.result <- nil
		case err := <-done:
			a.mu.Lock()
			a.live = false
			a.mu.Unlock()
			a.workers.Wait()
			if err != nil {
				if errors.Is(err, ErrWriterBusy) {
					// A prompt already left this client. Require receipt review.
					return Answer{}, ErrUnconfirmed
				}
				if errors.Is(err, ErrAccount) && a.message == "" && len(a.consumed) == 0 {
					return Answer{}, ErrAccountRejected
				}
				return Answer{}, err
			}
			if result.StopReason != "end_turn" {
				return Answer{}, ErrInterrupted
			}
			if a.unsafe {
				return Answer{}, ErrMismatch
			}

			answer := Answer{TurnID: ref.TurnID, Text: strings.TrimSpace(a.text.String())}
			if answer.Text == "" {
				if o.HasAttachments == nil || !o.HasAttachments() {
					return Answer{}, ErrFinal
				}
				answer.AttachmentsOnly = true
			}
			if o.GroupTurn != "" {
				c.Close()
				return r.verifyACP(ctx, ref, answer.AttachmentsOnly)
			}
			return answer, nil
		}
	}
}

func (a *acpSession) handle(c *connection, f frame) bool {
	a.mu.Lock()
	replay := a.replay
	a.mu.Unlock()
	if replay != nil {
		return replay.receive(f)
	}
	if f.Method == "mcp/message" {
		return a.mcp(c, f)
	}
	if f.Method != "session/update" && f.Method != "session/request_permission" {
		return false
	}
	var p struct {
		SessionID string
		Update    acpUpdate
		ToolCall  struct{ Title string }
		Options   []struct{ Kind, OptionID string }
	}
	if json.Unmarshal(f.Params, &p) != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.live || p.SessionID != a.id {
		return false
	}
	r := a.runtime
	if f.Method == "session/request_permission" {
		if !validRequestID(f.ID) {
			return false
		}
		choices := map[string]string{}
		e := Event{ID: rand.Text(), Kind: "approval", Text: clipped(p.ToolCall.Title)}
		for _, option := range p.Options {
			decision := ""
			switch option.Kind {
			case "allow_once":
				decision = "accept"
			case "reject_once":
				decision = "decline"
			}
			if decision != "" && option.OptionID != "" {
				e.Choices = append(e.Choices, decision)
				choices[decision] = option.OptionID
			}
		}
		if choices["decline"] == "" {
			return false
		}
		r.mu.Lock()
		op := r.op
		if _, dup := op.requests[string(f.ID)]; dup {
			r.mu.Unlock()
			return false
		}
		op.requests[string(f.ID)] = e.ID
		op.prompts[e.ID] = interaction{conn: c, event: e, request: f.ID, turn: op.turn, acpOptions: choices}
		r.mu.Unlock()
		r.emit(e)
		return true
	}
	u := p.Update
	switch u.SessionUpdate {
	case "agent_message_chunk":
		var block struct{ Type, Text string }
		if json.Unmarshal(u.Content, &block) != nil || block.Type != "text" {
			break
		}
		// Commentary stays in the local studio. Only the final message is eligible.
		if u.Meta.Jetbrains.Air.Phase == "commentary" {
			r.emit(Event{Kind: "text", ID: u.MessageID, Text: block.Text})
			break
		}
		if a.message != u.MessageID {
			a.message = u.MessageID
			a.text.Reset()
		}
		a.text.WriteString(block.Text)
		r.emit(Event{Kind: "text", ID: u.MessageID, Text: block.Text})
		if len(a.order) == 0 {
			r.emit(Event{Kind: "progress", Method: "running"})
		}
	case "agent_thought_chunk":
		// Only user-facing ACP text blocks, never raw reasoning or model metadata.
		var block struct{ Type, Text string }
		if json.Unmarshal(u.Content, &block) == nil && block.Type == "text" && block.Text != "" {
			r.emit(Event{Kind: "summary", ID: u.MessageID, Text: displayText(block.Text)})
		}
		if len(a.order) == 0 {
			r.emit(Event{Kind: "progress", Method: "think"})
		}
	case "tool_call", "tool_call_update":
		key := u.ToolCallID
		if key == "" {
			break
		}
		a.showTool(u)
		if u.Status == "completed" || u.Status == "failed" {
			delete(a.tools, key)
			a.order = slices.DeleteFunc(a.order, func(id string) bool { return id == key })
		} else {
			if _, ok := a.tools[key]; !ok {
				a.order = append(a.order, key)
				a.tools[key] = "running"
			}
			switch u.Kind {
			case "read", "search", "execute", "edit", "fetch", "think":
				a.tools[key] = u.Kind
			case "delete", "move":
				a.tools[key] = "edit"
			}
		}
		state := "running"
		if len(a.order) > 0 {
			state = a.tools[a.order[len(a.order)-1]]
		}
		r.mu.Lock()
		if len(r.op.prompts) > 0 {
			state = "approval"
		}
		r.mu.Unlock()
		r.emit(Event{Kind: "progress", Method: state})
	case "user_message_chunk":
		// External input during a public turn must never silently change the answer.
		if !a.steering && a.opts.GroupTurn != "" {
			a.unsafe = true
		}
	}
	return true
}

func (a *acpSession) mcp(c *connection, f frame) bool {
	if !validRequestID(f.ID) {
		return false
	}
	var p struct {
		ServerID, SessionID, ToolCallID, Method string
		Params                                  struct {
			Name      string
			Arguments json.RawMessage
		}
	}
	if json.Unmarshal(f.Params, &p) != nil || p.ServerID != a.server || len(a.cfg.GroupTools) == 0 {
		return false
	}
	reply := func(out object) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if c.write(ctx, object{"id": f.ID, "result": object{"result": out}}) != nil {
			c.fail(ErrDisconnected)
			return false
		}
		return true
	}
	switch p.Method {
	case "server/discover":
		reply(object{"resultType": "complete", "supportedVersions": []string{"2026-07-28"}, "capabilities": object{"tools": object{}}, "ttlMs": 0, "cacheScope": "private"})
	case "tools/list":
		list := []object{}
		for _, v := range a.cfg.GroupTools {
			list = append(list, object{"name": v["name"], "description": v["description"], "inputSchema": v["inputSchema"]})
		}
		if !reply(object{"resultType": "complete", "tools": list, "ttlMs": 0, "cacheScope": "private"}) {
			return true
		}
		select {
		case a.registered <- struct{}{}:
		default:
		}
	case "tools/call":
		a.mu.Lock()
		if !a.live || a.opts.Tool == nil || p.SessionID != a.id || p.ToolCallID == "" || a.consumed[p.ToolCallID] || !slices.ContainsFunc(a.cfg.GroupTools, func(t object) bool { return t["name"] == p.Params.Name }) {
			a.mu.Unlock()
			return false
		}
		if a.consumed == nil {
			a.consumed = map[string]bool{}
		}
		a.consumed[p.ToolCallID] = true
		a.workers.Add(1)
		a.mu.Unlock()
		go func() {
			defer a.workers.Done()
			a.toolLock.Lock()
			defer a.toolLock.Unlock()
			if a.ctx.Err() != nil {
				return
			}
			if len(p.Params.Arguments) == 0 {
				p.Params.Arguments = json.RawMessage("{}")
			}
			switch p.Params.Name {
			case "search_group_history":
				a.runtime.emit(Event{Kind: "progress", Method: "search"})
			case "read_attachment", "get_group_messages", "get_discussion", "list_attachments":
				a.runtime.emit(Event{Kind: "progress", Method: "read"})
			case "download_attachment":
				a.runtime.emit(Event{Kind: "progress", Method: "fetch"})
			case "attach_file":
				a.runtime.emit(Event{Kind: "progress", Method: "edit"})
			}
			out, err := a.opts.Tool(a.ctx, p.Params.Name, p.Params.Arguments)
			if err != nil {
				msg := out.Notice
				if msg == "" {
					msg = "工具调用未获授权或执行失败"
				}
				reply(object{"resultType": "complete", "isError": true, "content": acpText(msg)})
				return
			}
			content := acpText(out.Text)
			if prefix, data, ok := strings.Cut(out.ImageURL, ";base64,"); ok && strings.HasPrefix(prefix, "data:image/") {
				content = append(content, object{"type": "image", "mimeType": strings.TrimPrefix(prefix, "data:"), "data": data})
			}
			reply(object{"resultType": "complete", "content": content})
		}()
	default:
		return false
	}
	return true
}
