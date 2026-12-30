// Package assistant owns one assistant binding for a room and a member.
// The WebView sees its status, never its server credentials or checkpoints.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/wake"
)

type Status struct {
	TaskToken  string `json:"taskToken,omitempty"`
	Revision   uint64 `json:"revision"`
	GroupTurn  string `json:"groupTurn,omitempty"`
	ID         string `json:"assistantId"`
	Queued     int    `json:"queued"`
	WriterBusy bool   `json:"writerBusy,omitempty"`
	Paused     bool   `json:"paused"`
	Registered bool   `json:"registered"`
	Target     string `json:"target"`
	Waiting    string `json:"waiting"`

	Enabled bool   `json:"enabled"`
	State   string `json:"state"`
	Detail  string `json:"detail"`
	Mode    string `json:"mode"`
	Name    string `json:"name"`
	Pending int    `json:"pending"`
	Blocked bool   `json:"blocked"`
}

type Hooks struct {
	ID    string
	Event func(string)

	TestCLI string
	Reserve func(string) bool
	Members func() []wake.Member
	Changed func(Status, bool)
}

type storage interface {
	Load(profile.Account) (binding.State, error)
	Legacy(profile.Account) (*binding.Config, error)
	Save(profile.Account, binding.State) error
	Clear(profile.Account) error
	Abort(profile.Account, string) error
}

type peer interface {
	Assistant(context.Context, string, string, json.RawMessage) (json.RawMessage, error)
	Call(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

type connection struct {
	context.Context
	cancel context.CancelFunc
	peer   peer
}

type Controller struct {
	studio  studio
	rate    wake.RateLimit
	ctx     context.Context
	account profile.Account
	store   storage
	hooks   Hooks
	change  chan struct{}
	// Reconnects and explicit settings changes take turns. Losing a link
	// must still cancel an in-flight operation without waiting for this lock.
	op        sync.Mutex
	loaded    bool
	loadErr   error
	legacy    *binding.Config
	saved     binding.State
	remember  bool
	leaving   bool
	link      sync.Mutex
	conn      *connection
	current   *run
	preparing context.CancelFunc
	stopping  int
	// Status delivery is ordered, including callbacks from the worker.
	display sync.Mutex
	status  Status
}

var (
	offline = errors.New("请等待群聊重新连接。")
	invalid = errors.New("请检查项目助手设置。")
	blocked = errors.New("上次创建会话的结果未确认，请先在 Codex 核对，再决定是否删除该绑定。")
)

func New(ctx context.Context, store storage, a profile.Account, hooks Hooks) *Controller {
	return &Controller{ctx: ctx, account: a, store: store, hooks: hooks, change: make(chan struct{}, 1), status: Status{State: "off"}}
}

func encode(value any) json.RawMessage {
	buf, _ := json.Marshal(value)
	return buf
}

func (c *Controller) update(change func(*Status)) {
	c.display.Lock()
	defer c.display.Unlock()
	change(&c.status)
	c.status.Revision++
	c.status.ID = c.hooks.ID
	c.hooks.Changed(c.status, c.remember)
}

func (c *Controller) snapshot() Status {
	c.display.Lock()
	defer c.display.Unlock()
	return c.status
}

func (c *Controller) failed(err error) {
	c.update(func(s *Status) {
		s.State, s.Detail = "error", err.Error()
		s.Blocked = c.saved.Fork != nil || c.loadErr != nil
	})
}

func (c *Controller) reserve(thread string) error {
	if c.hooks.Reserve != nil && !c.hooks.Reserve(thread) {
		return errors.New("此助手会话已用于其他群，请核对本机助手绑定。")
	}
	return nil
}

func (c *Controller) load() error {
	if !c.loaded {
		c.loaded = true
		c.saved, c.loadErr = c.store.Load(c.account)
		// Complete a known creation even if the process exited before the last
		// settings write. An unknown ID stays blocked to avoid duplicate creation.
		if f := c.saved.Fork; c.loadErr == nil && f != nil && f.Thread != "" {
			cfg := f.Config
			cfg.Thread, cfg.Managed, cfg.Mode = f.Thread, true, "managed"
			next := binding.State{Config: &cfg}
			if f.Source == cfg.Thread || binding.Validate(cfg) != nil {
				c.loadErr = invalid
			} else if c.loadErr = c.store.Save(c.account, next); c.loadErr == nil {
				c.saved = next
			}
		}
		if c.loadErr == nil && c.saved.Fork == nil && c.saved.Config == nil {
			c.legacy, c.loadErr = c.store.Legacy(c.account)
		}
		c.remember = c.saved.Config != nil || c.saved.Fork != nil || c.legacy != nil
		if cfg := c.saved.Config; cfg != nil && c.loadErr == nil && (cfg.GroupTools || len(c.saved.Pending) > 0) {
			c.loadErr = c.reserve(cfg.Thread)
		}
		c.update(func(s *Status) {
			s.Pending = len(c.saved.Pending)
			if cfg := c.saved.Config; cfg != nil {
				s.Name = cfg.Name
				s.Detail = "已保存，等待连接群聊"
				if cfg.Disabled {
					s.Detail = "助手已停用"
				} else {
					s.Enabled = true
				}
			} else if c.legacy != nil {
				s.Name = c.legacy.Name
				s.Detail = "旧绑定待启用"
				if c.legacy.LegacyReview != nil {
					s.Detail += "，旧任务请手动核对，不会自动回帖"
				}
			}
		})
	}
	if c.loadErr != nil {
		return c.loadErr
	}
	if c.saved.Fork != nil {
		return blocked
	}
	return nil
}

func (c *Controller) Online(p peer) {
	ctx, cancel := context.WithCancel(c.ctx)
	c.setConnection(&connection{ctx, cancel, p})
}

func (c *Controller) Offline() { c.setConnection(nil) }

func (c *Controller) setConnection(next *connection) {
	c.link.Lock()
	if c.conn != nil {
		c.conn.cancel()
		// The live task can outlast a reconnect. Explicit share grants cannot.
		if c.current != nil {
			c.current.shares.rotate()
		}
	}
	c.conn = next
	c.link.Unlock()
	c.wake()
}

func (c *Controller) wake() {
	select {
	case c.change <- struct{}{}:
	default:
	}
}

func (c *Controller) connection() *connection {
	c.link.Lock()
	defer c.link.Unlock()
	return c.conn
}

func (c *Controller) Run() {
	c.op.Lock()
	if err := c.load(); err != nil {
		c.failed(err)
	} else {
		c.refresh()
	}
	c.op.Unlock()
	for {
		select {
		case <-c.ctx.Done():
			c.op.Lock()
			c.stop(false)
			c.op.Unlock()
			return
		case <-c.change:
			c.op.Lock()
			c.refresh()
			c.op.Unlock()
		}
	}
}

func (c *Controller) refresh() {
	if c.leaving || c.ctx.Err() != nil || c.load() != nil || c.saved.Config == nil || c.saved.Config.Disabled {
		return
	}
	conn := c.connection()
	if r := c.current; r != nil && !r.cfg.GroupTools && c.snapshot().Pending == 0 {
		// The previous session was opened for receipt lookup only. Its queue
		// remains held until the new session is durably bound.
		c.stop(false)
	}
	if r := c.current; r != nil && r.ctx.Err() == nil {
		if conn == nil {
			r.online.Store(nil)
			r.queue.Connected(false)
			c.update(func(s *Status) { s.Registered = false; s.Detail = "群已断线，本机任务仍可执行" })
			return
		}
		if r.online.Load() == conn {
			return
		}
		ctx, cancel := c.activation(conn)
		defer cancel()
		if err := r.attach(ctx, conn, false); err != nil && conn.Err() == nil {
			c.failed(err)
			c.retry(conn)
		}
		return
	}
	if err := c.start(conn, *c.saved.Config); err != nil && (conn == nil || conn.Err() == nil) {
		c.failed(err)
	}
}

func (c *Controller) retry(conn *connection) {
	time.AfterFunc(10*time.Second, func() {
		if c.ctx.Err() == nil && conn.Err() == nil && c.connection() == conn {
			select {
			case c.change <- struct{}{}:
			default:
			}
		}
	})
}

func (c *Controller) worker() *run {
	c.link.Lock()
	defer c.link.Unlock()
	return c.current
}

func (c *Controller) Discussion(id, state string) {
	if r := c.worker(); r != nil {
		r.input.Lock()
		q := r.queue
		r.input.Unlock()
		if q != nil {
			if err := q.Discussion(id, state); err != nil {
				r.eventError(err)
			}
		}
	}
}

func (c *Controller) Accept(msg wake.Message) {
	c.link.Lock()
	r := c.current
	c.link.Unlock()
	if r != nil {
		r.accept(msg)
	}
}

func (c *Controller) stop(revoke bool) {
	c.link.Lock()
	r := c.current
	c.current = nil
	c.link.Unlock()
	if r == nil {
		return
	}
	r.cancel()
	r.shutdown()
	if conn := r.online.Load(); revoke && conn != nil && conn.Err() == nil {
		ctx, cancel := context.WithTimeout(conn, 4*time.Second)
		defer cancel()
		_, _ = conn.peer.Assistant(ctx, r.cfg.Version, "bot", encode(map[string]string{"assistantId": r.cfg.ID, "name": ""}))
	}
	c.update(func(s *Status) { s.Enabled = false; s.Mode = ""; s.WriterBusy = false })
}

// Activation is serialized by op. Disable and leave must be able to cancel
// a stalled CLI check or registration before they can acquire that lock.
func (c *Controller) activation(conn *connection) (context.Context, func()) {
	parent := c.ctx
	if conn != nil {
		parent = conn
	}
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	c.link.Lock()
	c.preparing = cancel
	if c.stopping > 0 {
		cancel()
	}
	c.link.Unlock()
	return ctx, func() {
		c.link.Lock()
		c.preparing = nil
		c.link.Unlock()
		cancel()
	}
}

func (c *Controller) interrupt() func() {
	c.link.Lock()
	c.stopping++
	if c.preparing != nil {
		c.preparing()
	}
	r := c.current
	c.link.Unlock()
	if r != nil {
		r.revoke()
	}
	return func() {
		c.link.Lock()
		c.stopping--
		c.link.Unlock()
	}
}

func (c *Controller) Leave() error {
	resume := c.interrupt()
	defer resume()
	c.op.Lock()
	defer c.op.Unlock()
	c.load()
	if err := c.remove(); err != nil {
		return err
	}
	c.leaving = true
	return nil
}

// The registration cursor excludes messages already present when the bot
// became visible, even when the WebSocket races ahead of the RPC response.
func (r *run) accept(msg wake.Message) {
	r.input.Lock()
	defer r.input.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	if r.queue == nil || r.online.Load() == nil {
		r.waiting = append(r.waiting, msg)
		return
	}
	n, err := strconv.ParseInt(msg.Cursor, 10, 64)
	if err != nil || n <= r.after || !r.queue.Accept(msg, true) {
		return
	}
	r.queueProgress(msg)
	if notify := r.c.hooks.Event; notify != nil && r.queue.AwaitingApproval(msg.ID) {
		notify("approval")
	}
}
