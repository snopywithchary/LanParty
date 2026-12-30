package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// Settings are applied at ACP session setup only. Never alter another writer's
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
	acpOptions map[string]string
	conn       *connection
	event      Event
	request    json.RawMessage

	turn string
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
	requests     map[string]string // ACP request ID -> pending local key, empty once resolved.
	finished     bool
	thread, turn string

	direct bool
	done   chan struct{}

	actions chan control

	prompts map[string]interaction
}

type Runtime struct {
	cfg    Config
	notify func(Event)
	work   sync.Mutex

	mu   sync.Mutex
	conn *connection
	op   *operation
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
	return r.askACP(ctx, id, text, o)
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
	option := q.acpOptions[decision]
	if option == "" {
		r.mu.Unlock()
		return ErrDecision
	}
	result := object{"outcome": object{"outcome": "selected", "optionId": option}}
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
