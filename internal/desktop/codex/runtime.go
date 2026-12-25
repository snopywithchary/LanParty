package codex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

// Settings are applied at turn/start only. Never alter another writer's
// policy or persist changes in a Desktop configuration file.
type Settings struct {
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Reviewer string `json:"reviewer,omitempty"`
	Sandbox  string `json:"sandbox,omitempty"`
}

func (s Settings) Valid() bool {
	return (s.Reviewer == "" || s.Reviewer == "user" || s.Reviewer == "auto_review") &&
		(s.Sandbox == "" || s.Sandbox == "readOnly" || s.Sandbox == "workspaceWrite") &&
		len(s.Model) <= 200 && len(s.Effort) <= 32 && !strings.ContainsAny(s.Model+s.Effort, "\x00\r\n")
}

func (s Settings) apply(p object) error {
	if !s.Valid() {
		return ErrUnsupported
	}
	p["approvalPolicy"] = "on-request"
	p["approvalsReviewer"] = "user"
	if s.Reviewer != "" {
		p["approvalsReviewer"] = s.Reviewer
	}
	if s.Sandbox != "" {
		p["sandboxPolicy"] = object{"type": s.Sandbox}
	}
	if s.Model != "" {
		p["model"] = s.Model
	}
	if s.Effort != "" {
		p["effort"] = s.Effort
	}
	return nil
}

type Event struct {
	Method    string     `json:"method,omitempty"`
	Kind      string     `json:"kind"`
	ID        string     `json:"id,omitempty"`
	Text      string     `json:"text,omitempty"`
	Detail    string     `json:"detail,omitempty"`
	Choices   []string   `json:"choices,omitempty"`
	Questions []Question `json:"questions,omitempty"`
}
type Question struct {
	ID       string `json:"id"`
	Header   string `json:"header"`
	Question string `json:"question"`
	IsOther  bool   `json:"isOther"`
	IsSecret bool   `json:"isSecret"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options,omitempty"`
}
type interaction struct {
	conn        *connection
	event       Event
	request     json.RawMessage
	permissions json.RawMessage
	turn        string
}
type control struct {
	expected string
	ctx      context.Context
	text     string
	prepare  func(string) error
	result   chan error
	stop     bool
}
type operation struct {
	groupTurn    string
	requests     map[string]string // Native request ID -> pending local key, empty once resolved.
	finished     bool
	thread, turn string
	early        []frame
	direct       bool
	done         chan struct{}
	signal       chan struct{}
	actions      chan control
	tools        chan toolCall
	prompts      map[string]interaction
}

type Runtime struct {
	cfg    Config
	notify func(Event)
	work   sync.Mutex
	events sync.Mutex
	mu     sync.Mutex
	conn   *connection
	op     *operation
}

var ErrInactive = errors.New("该轮已结束或由外部客户端管理")
var ErrDecision = errors.New("审批或提问已失效，或选择不可用")

func NewRuntime(cfg Config, notify func(Event)) *Runtime { return &Runtime{cfg: cfg, notify: notify} }

func (r *Runtime) emit(e Event) {
	if r.notify != nil {
		r.notify(e)
	}
}

// Close is used between batches after the last task relinquishes the worker.
func (r *Runtime) Close() {
	r.work.Lock()
	defer r.work.Unlock()
	r.disconnect()
}

func (r *Runtime) disconnect() {
	r.mu.Lock()
	c := r.conn
	r.conn = nil
	r.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (r *Runtime) Ask(ctx context.Context, id, text string, o Options) (Answer, error) {
	r.work.Lock()
	defer r.work.Unlock()
	// Once an input has a checkpoint, a transport failure can only lead to
	// read-back of that exact input. Neither path below submits a second turn.
	ref := o.Previous
	save := o.Save
	o.Save = func(next TurnRef) error {
		if save != nil {
			if err := save(next); err != nil {
				return err
			}
		}
		ref = &next
		return nil
	}
	delay := 250 * time.Millisecond
	for {
		answer, err := r.attempt(ctx, id, text, o)
		if ctx.Err() != nil {
			return Answer{}, ctx.Err()
		}
		if err == nil || ref == nil || !(errors.Is(err, ErrDisconnected) || errors.Is(err, ErrTimeout) || errors.Is(err, ErrUnavailable)) {
			return answer, err
		}
		if errors.Is(err, ErrDisconnected) {
			r.disconnect()
		}
		r.emit(Event{Kind: "status", Text: "连接中断，正在核对原始输入…"})
		o.mode("verify")
		o.Previous = ref
		text = ""
		select {
		case <-ctx.Done():
			return Answer{}, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(15*time.Second, 2*delay)
	}
}

func (r *Runtime) attempt(ctx context.Context, id, text string, o Options) (Answer, error) {
	if id == "" || r.cfg.CWD == "" || o.Previous == nil && strings.TrimSpace(text) == "" {
		return Answer{}, ErrSession
	}
	if o.Previous != nil && (o.Previous.ThreadID != id || o.Previous.ClientID == "") {
		return Answer{}, ErrMismatch
	}
	r.mu.Lock()
	c := r.conn
	r.mu.Unlock()
	if c != nil {
		select {
		case <-c.done:
			r.disconnect()
			c = nil
		default:
		}
	}
	if c == nil {
		var err error
		c, err = r.cfg.open(ctx, r.receive)
		if err != nil {
			return Answer{}, err
		}
		r.mu.Lock()
		r.conn = c
		r.mu.Unlock()
	}
	if _, err := r.cfg.inspect(ctx, c.call, id); err != nil {
		return Answer{}, err
	}
	op := &operation{thread: id, groupTurn: o.GroupTurn, done: make(chan struct{}), actions: make(chan control), signal: make(chan struct{}, 1), prompts: map[string]interaction{}}
	stopTools := op.serveTools(ctx, c, o.Tool)
	defer stopTools()
	r.mu.Lock()
	r.op = op
	r.mu.Unlock()
	defer func() {
		r.events.Lock()
		defer r.events.Unlock()
		r.mu.Lock()
		r.op = nil
		close(op.done)
		r.mu.Unlock()
		for id := range op.prompts {
			r.emit(Event{Kind: "resolved", ID: id})
		}
	}()
	o.runtime = r
	o.op = op
	return r.cfg.exchange(ctx, c.call, id, text, o)
}

// DirectTurn identifies the operation before an insertion prepares attachments.
func (r *Runtime) DirectTurn() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.op == nil || r.op.finished || !r.op.direct {
		return ""
	}
	return r.op.turn
}

func (r *Runtime) send(a control) error {
	r.mu.Lock()
	op := r.op
	active := op != nil && !op.finished && op.direct && op.turn != "" && (a.expected == "" || op.turn == a.expected)
	r.mu.Unlock()
	if !active {
		return ErrInactive
	}
	a.result = make(chan error, 1)
	select {
	case op.actions <- a:
	case <-op.done:
		return ErrInactive
	case <-a.ctx.Done():
		return a.ctx.Err()
	}
	// Once handed off the worker owns the durable decision.
	return <-a.result
}

func (r *Runtime) Steer(ctx context.Context, text string, prepare func(string) error) error {
	if strings.TrimSpace(text) == "" {
		return ErrDecision
	}
	return r.send(control{ctx: ctx, text: text, prepare: prepare})
}
func (r *Runtime) Interrupt(ctx context.Context) error { return r.send(control{ctx: ctx, stop: true}) }

// InterruptTurn pins a delayed confirmation to the turn the user saw.
func (r *Runtime) InterruptTurn(ctx context.Context, expected string) error {
	if expected == "" {
		return ErrInactive
	}
	return r.send(control{ctx: ctx, stop: true, expected: expected})
}

func (o Options) act(a control, ref *TurnRef, call Call) (err error) {
	if ref.TurnID == "" {
		return ErrInactive
	}
	if a.stop {
		return call(a.ctx, "turn/interrupt", object{"threadId": ref.ThreadID, "turnId": ref.TurnID}, &struct{}{})
	}
	id := clientID()
	if a.prepare != nil {
		if err = a.prepare(id); err != nil {
			return err
		}
	}
	next := *ref
	next.InputIDs = append(slices.Clone(ref.InputIDs), id)
	if err = o.save(next); err != nil {
		return err
	}
	*ref = next
	var out struct{ TurnID string }
	err = call(a.ctx, "turn/steer", object{"threadId": ref.ThreadID, "expectedTurnId": ref.TurnID, "clientUserMessageId": id, "input": textInput(a.text)}, &out)
	if err != nil {
		return err
	}
	if out.TurnID != ref.TurnID {
		return ErrMismatch
	}
	return nil
}

func textInput(text string) []object {
	return []object{{"type": "text", "text": text, "text_elements": []string{}}}
}

func (c *connection) canReply() bool {
	if c == nil || c.writes == nil || c.done == nil {
		return false
	}
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

func (r *Runtime) pendingLocked(key string) (interaction, bool) {
	op := r.op
	if op == nil || op.finished || op.turn == "" || !r.conn.canReply() {
		return interaction{}, false
	}
	q, ok := op.prompts[key]
	return q, ok && q.conn == r.conn && q.turn == op.turn &&
		(op.direct || (op.groupTurn != "" && q.event.Kind == "approval"))
}

// CanRespondToGroup only exposes live requests for this assistant's current group task.
func (r *Runtime) CanRespondToGroup(groupTurn, key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.pendingLocked(key)
	return ok && groupTurn != "" && r.op.groupTurn == groupTurn
}

func (r *Runtime) Respond(ctx context.Context, key, decision string, answers map[string][]string) error {
	r.mu.Lock()
	q, ok := r.pendingLocked(key)
	if !ok {
		r.mu.Unlock()
		return ErrDecision
	}
	result := object{}
	switch q.event.Kind {
	case "question":
		parsed := object{}
		for _, question := range q.event.Questions {
			values := answers[question.ID]
			if len(values) == 0 {
				r.mu.Unlock()
				return ErrDecision
			}
			for _, v := range values {
				if strings.TrimSpace(v) == "" || len(v) > 16000 {
					r.mu.Unlock()
					return ErrDecision
				}
			}
			parsed[question.ID] = object{"answers": values}
		}
		result["answers"] = parsed
	case "approval":
		if !slices.Contains(q.event.Choices, decision) {
			r.mu.Unlock()
			return ErrDecision
		}
		if len(q.permissions) > 0 {
			result = object{"permissions": object{}, "scope": "turn"}
			if decision == "accept" {
				result["permissions"] = q.permissions
			}
		} else {
			result["decision"] = decision
		}
	default:
		r.mu.Unlock()
		return ErrDecision
	}
	delete(r.op.prompts, key)
	r.op.requests[string(q.request)] = ""
	r.mu.Unlock()
	defer r.emit(Event{Kind: "resolved", ID: key})
	write, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return q.conn.write(write, object{"id": q.request, "result": result})
}

func clipped(s string) string {
	if len(s) > 32000 {
		return string([]rune(s)[:min(len([]rune(s)), 8000)]) + "…"
	}
	return s
}

func validRequestID(id json.RawMessage) bool {
	if len(id) == 0 || string(id) == "null" {
		return false
	}
	if id[0] == '"' {
		var s string
		return json.Unmarshal(id, &s) == nil && s != ""
	}
	var n int64
	return json.Unmarshal(id, &n) == nil
}

func (r *Runtime) handle(c *connection, f frame) bool {
	var p struct {
		ThreadID, TurnID, ItemID, Delta, Reason, Command, Cwd, GrantRoot, Diff string
		Tool, CallID, Namespace                                                string
		Arguments                                                              json.RawMessage
		RequestID, Permissions, AdditionalPermissions, NetworkApprovalContext  json.RawMessage
		AvailableDecisions                                                     []json.RawMessage
		Questions                                                              []Question
		Item                                                                   struct {
			Type, ID, Command, Status, Tool, Name, Text, AggregatedOutput string
			Changes                                                       []struct{ Path, Diff string }
		}
		Turn   struct{ ID, Status string }
		Error  struct{ Message string }
		Review struct{ Status, Rationale, Reason string }
	}
	if json.Unmarshal(f.Params, &p) != nil {
		return false
	}
	request := len(f.ID) > 0 && string(f.ID) != "null"
	if p.TurnID == "" {
		p.TurnID = p.Turn.ID
	}
	r.mu.Lock()
	op := r.op
	if op == nil || r.conn != c || op.finished || p.ThreadID != op.thread || (op.turn != "" && p.TurnID != "" && p.TurnID != op.turn) {
		r.mu.Unlock()
		return false
	}
	approval := f.Method == "item/commandExecution/requestApproval" || f.Method == "item/fileChange/requestApproval" || f.Method == "item/permissions/requestApproval"
	resolved := !request && f.Method == "serverRequest/resolved"
	completed := !request && f.Method == "turn/completed" && p.TurnID != ""
	if !op.direct && (op.groupTurn == "" || !(approval || resolved || completed)) {
		r.mu.Unlock()
		return false
	}
	if approval && (!request || p.TurnID == "" || !c.canReply() || !validRequestID(f.ID)) {
		r.mu.Unlock()
		return false
	}
	if request && f.Method == "item/tool/call" && (op.tools == nil || p.TurnID == "" || p.CallID == "" || p.Namespace != "" || p.Tool == "" || len(p.Arguments) == 0) {
		r.mu.Unlock()
		return false
	}
	if resolved {
		if !validRequestID(p.RequestID) {
			r.mu.Unlock()
			return false
		}
		if op.requests == nil {
			op.requests = make(map[string]string)
		}
		key := op.requests[string(p.RequestID)]
		op.requests[string(p.RequestID)] = ""
		delete(op.prompts, key)
		r.mu.Unlock()
		if key != "" {
			r.emit(Event{ID: key, Kind: "resolved"})
		}
		return true
	}
	// An RPC may precede the start acknowledgement or queue consumption.
	// Only replay it after the exact input has been matched and saved.
	if op.turn == "" {
		op.early = append(op.early, f)
		r.mu.Unlock()
		return true
	}
	if completed {
		op.finished = true
		prompts := op.prompts
		op.prompts = nil
		r.mu.Unlock()
		for key := range prompts {
			r.emit(Event{ID: key, Kind: "resolved"})
		}
		select {
		case op.signal <- struct{}{}:
		default:
		}
		return true
	}
	if request {
		if p.TurnID == "" {
			r.mu.Unlock()
			return false
		}
		if f.Method == "item/tool/call" {
			r.mu.Unlock()
			select {
			case op.tools <- toolCall{id: f.ID, name: p.Tool, args: p.Arguments}:
				return true
			default:
				return false
			}
		}
		if _, seen := op.requests[string(f.ID)]; seen {
			r.mu.Unlock()
			return true
		}
		e := Event{Kind: "approval", Method: f.Method, ID: rand.Text(), Text: p.Command, Detail: p.Reason}
		q := interaction{conn: c, turn: p.TurnID, request: f.ID}
		switch f.Method {
		case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
			if e.Text == "" {
				e.Text = "请求修改文件 " + p.GrantRoot
				if f.Method == "item/commandExecution/requestApproval" {
					e.Text = "请求执行命令"
				}
			}
			e.Detail += "\n" + p.Cwd
			for _, v := range []json.RawMessage{p.AdditionalPermissions, p.NetworkApprovalContext} {
				if len(v) > 0 && string(v) != "null" {
					e.Detail += "\n" + string(v)
				}
			}
			for _, choice := range []string{"accept", "acceptForSession", "decline", "cancel"} {
				if p.AvailableDecisions == nil || slices.ContainsFunc(p.AvailableDecisions, func(v json.RawMessage) bool { return string(v) == `"`+choice+`"` }) {
					e.Choices = append(e.Choices, choice)
				}
			}
			if len(e.Choices) == 0 {
				r.mu.Unlock()
				return false
			}
		case "item/permissions/requestApproval":
			if len(p.Permissions) == 0 || p.Permissions[0] != '{' {
				r.mu.Unlock()
				return false
			}
			q.permissions = p.Permissions
			e.Text = "申请本轮权限"
			e.Detail += "\n" + string(p.Permissions)
			e.Choices = []string{"accept", "decline"}
		case "item/tool/requestUserInput":
			if len(p.Questions) == 0 {
				r.mu.Unlock()
				return false
			}
			e.Kind = "question"
			e.Questions = p.Questions
			e.Text = "助手需要补充信息"
		default:
			r.mu.Unlock()
			return false
		}
		if op.requests == nil {
			op.requests = make(map[string]string)
		}
		op.requests[string(f.ID)] = e.ID
		q.event = e
		op.prompts[e.ID] = q
		r.mu.Unlock()
		r.emit(e)
		return true
	}
	r.mu.Unlock()
	switch f.Method {
	case "item/agentMessage/delta":
		r.emit(Event{Kind: "text", ID: p.ItemID, Text: clipped(p.Delta)})
	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		r.emit(Event{Kind: "output", ID: p.ItemID, Text: clipped(p.Delta)})
	case "turn/diff/updated":
		r.emit(Event{Kind: "diff", Text: "文件变更", Detail: clipped(p.Diff)})
	case "item/started", "item/completed":
		it := p.Item
		detail := it.AggregatedOutput
		label := it.Type + " " + it.Command + it.Tool + it.Name
		if it.Type == "agentMessage" || it.Type == "userMessage" || it.Type == "reasoning" {
			return true
		}
		for _, ch := range it.Changes {
			detail += "\n" + ch.Path + "\n" + ch.Diff
		}
		r.emit(Event{Kind: "item", ID: it.ID, Text: strings.TrimSpace(label) + " " + it.Status, Detail: clipped(detail)})
	case "item/autoApprovalReview/completed", "item/guardianApprovalReview/completed":
		label := "自动审批 " + p.Review.Status
		switch p.Review.Status {
		case "approved":
			label = "自动审批已通过"
		case "denied":
			label = "自动审批已拒绝"
		case "timedOut":
			label = "自动审批超时"
		case "aborted":
			label = "自动审批已中止"
		}
		detail := p.Review.Rationale
		if detail == "" {
			detail = p.Review.Reason
		}
		r.emit(Event{Kind: "review", Text: label, Detail: clipped(detail)})
	case "error":
		r.emit(Event{Kind: "error", Text: "Codex 执行异常", Detail: clipped(p.Error.Message)})
	}
	return true
}

func (r *Runtime) receive(c *connection, f frame) bool {
	r.events.Lock()
	defer r.events.Unlock()
	return r.handle(c, f)
}
func (o Options) bind(id string) {
	if o.op == nil {
		return
	}
	r := o.runtime
	r.events.Lock()
	defer r.events.Unlock()
	r.mu.Lock()
	o.op.turn = id
	early := o.op.early
	o.op.early = nil
	c := r.conn
	r.mu.Unlock()
	for _, f := range early {
		if !r.handle(c, f) && f.Method == "item/tool/call" {
			// Only reply to a buffered call for our pinned turn. In particular,
			// never resolve another writer's early approval.
			var p struct{ TurnID string }
			if json.Unmarshal(f.Params, &p) == nil && p.TurnID == id {
				c.rejectRequest(f)
			}
		}
	}
}
