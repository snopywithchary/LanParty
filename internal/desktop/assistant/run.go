package assistant

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"tongpin.local/lan/internal/protocol"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/task"
	"tongpin.local/lan/internal/desktop/wake"
)

type asker interface {
	Ask(context.Context, string, string, codex.Options) (codex.Answer, error)
}

// A worker belongs to the assistant. Its Codex turn outlives a lost group link.
type run struct {
	progress   reportState
	c          *Controller
	ctx        context.Context
	cancel     context.CancelFunc
	online     atomic.Pointer[connection]
	revoking   atomic.Bool
	settings   atomic.Pointer[binding.Config]
	journal    sync.Mutex
	active     *binding.Pending
	addition   *insertion
	extra      []*task.Task
	activeKind atomic.Value

	model   asker
	cfg     binding.Config
	rules   wake.Config
	input   sync.Mutex
	after   int64
	waiting []wake.Message
	queue   *wake.Queue
	shares  shares
	// Recovery must finish before this binding can run a new turn.
	work       sync.Mutex
	recovering sync.WaitGroup
	pending    []binding.Pending
	groupBusy  atomic.Bool
	lastErr    error
}

func (r *run) config() binding.Config {
	if cfg := r.settings.Load(); cfg != nil {
		return *cfg
	}
	return r.cfg
}
func (r *run) policy() wake.Config {
	cfg := r.config()
	rules := r.rules
	rules.Name = cfg.Name
	rules.AllMembers = cfg.AllMembers
	rules.Allow = nil
	for _, p := range cfg.People {
		rules.Allow = append(rules.Allow, p.UID)
	}
	return rules
}
func (c *Controller) register(setup context.Context, conn *connection, cfg binding.Config, model asker) error {
	if setup.Err() != nil || (conn != nil && conn.Err() != nil) {
		return offline
	}
	ctx, cancel := context.WithCancel(c.ctx)
	r := &run{ctx: ctx, cancel: cancel, c: c, model: model, cfg: cfg, pending: slices.Clone(c.saved.Pending)}
	if actual, ok := model.(codex.Config); ok {
		actual.ManagedID = cfg.Thread
		r.model = codex.NewRuntime(actual, r.event)
	}
	r.shares.scope = rand.Text()
	r.rules = wake.Config{Name: cfg.Name, UID: protocol.AssistantUID(c.account.MemberID, cfg.ID), AllMembers: cfg.AllMembers, Members: c.hooks.Members,
		Run: r.reply, Group: r.group, Report: r.queueReport, Rate: &c.rate, Policy: r.policy,
		Changed: func(n int, paused bool) {
			c.update(func(s *Status) {
				s.Queued, s.Paused = n, paused
				if !paused || n == 0 {
					if s.WriterBusy {
						s.State, s.Detail = "idle", ""
					}
					s.WriterBusy = false
				}
			})
		}}
	r.rules.Storage, _ = c.store.(wake.Storage)
	r.queue = wake.New(ctx, r.rules)
	if err := r.queue.Restore(true); err != nil {
		cancel()
		return errors.New("队列恢复失败，已保留本机记录。")
	}
	c.link.Lock()
	c.current = r
	c.link.Unlock()
	if conn == nil {
		r.queue.Connected(false)
		c.update(func(s *Status) {
			s.Enabled = true
			s.Registered = false
			s.Name = cfg.Name
			s.State = "idle"
			s.Pending = len(r.pending)
			s.Detail = "群已断线，本机任务仍可执行"
		})
		r.queue.Hold(!cfg.GroupTools || slices.ContainsFunc(r.pending, func(j binding.Pending) bool { return !j.Ready }))
		return nil
	}
	if err := r.attach(setup, conn, true); err != nil {
		c.stop(true)
		return err
	}
	return nil
}
func (r *run) announce(ctx context.Context, conn *connection, cfg binding.Config, edit bool) (int64, error) {
	var allowed []string
	for _, p := range cfg.People {
		allowed = append(allowed, p.UID)
	}
	args := map[string]any{"assistantId": cfg.ID, "name": cfg.Name, "project": cfg.Project, "responsibility": cfg.Responsibility, "allMembers": cfg.AllMembers, "allowed": allowed, "update": edit}
	raw, err := conn.peer.Assistant(ctx, cfg.Version, "bot", encode(args))
	if err != nil {
		return 0, err
	}
	var res struct{ Cursor string }
	if json.Unmarshal(raw, &res) != nil {
		return 0, invalid
	}
	n, err := strconv.ParseInt(res.Cursor, 10, 64)
	if err != nil || n < 0 {
		return 0, invalid
	}
	return n, nil
}

func (r *run) attach(ctx context.Context, conn *connection, initial bool) error {
	r.queue.Hold(true)
	cfg := r.config()
	after, err := r.announce(ctx, conn, cfg, false)
	if err != nil || ctx.Err() != nil || conn.Err() != nil || r.ctx.Err() != nil {
		r.queue.Connected(false)
		r.queue.Hold(!cfg.GroupTools)
		if err != nil {
			return err
		}
		return offline
	}
	r.input.Lock()
	r.after = after
	r.online.Store(conn)
	waiting := r.waiting
	r.waiting = nil
	r.input.Unlock()
	r.c.update(func(s *Status) {
		s.Enabled = true
		s.Registered = true
		s.Name = cfg.Name
		if initial {
			s.State = "idle"
			s.Pending = len(r.pending)
			s.Detail = "等待群内点名 @" + cfg.Name
		}
	})
	for _, m := range waiting {
		r.accept(m)
	}
	r.queue.Connected(true)
	queued, _ := r.queue.Snapshot()
	for _, m := range queued {
		r.queueProgress(m)
	}
	r.showProgress("")
	if initial && len(r.pending) == 0 && len(queued) == 0 {
		r.queue.Hold(!cfg.GroupTools)
		return nil
	}
	if !initial && r.groupBusy.Load() {
		_, _ = r.call(ctx, "bot.busy", encode(map[string]bool{"busy": true}))
	}
	r.recovering.Add(1)
	go func() {
		defer r.recovering.Done()
		r.work.Lock()
		defer r.work.Unlock()
		if r.ctx.Err() != nil || r.online.Load() != conn {
			return
		}
		r.syncDiscussions(conn)
		if len(r.pending) > 0 {
			r.finishReview()
		} else {
			r.report("idle", "等待群内点名 @"+r.config().Name)
			r.queue.Hold(!cfg.GroupTools)
		}
	}()
	return nil
}

// Refuse late publication before requesting interruption. An external writer
// cannot be interrupted and is never sent a control command.
func (r *run) revoke() {
	if !r.revoking.Swap(true) {
		if rt, ok := r.model.(*codex.Runtime); ok && rt.DirectTurn() != "" {
			ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second)
			_ = rt.Interrupt(ctx)
			cancel()
		}
	}
	r.cancel()
}

func (r *run) shutdown() {
	r.input.Lock()
	q := r.queue
	r.input.Unlock()
	if q != nil {
		q.Cancel()
		q.Wait()
	}
	r.recovering.Wait()
	r.work.Lock()
	r.c.saved.Pending = r.pending
	if r.c.saved.Config != nil && r.c.saved.Config.Thread == r.cfg.Thread {
		cfg := r.config()
		r.c.saved.Config = &cfg
	}
	if m, ok := r.model.(*codex.Runtime); ok {
		m.Close()
	}
	r.work.Unlock()
}

func (r *run) call(ctx context.Context, action string, data json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.revoking.Load() && action == "send" {
		return nil, context.Canceled
	}
	conn := r.online.Load()
	if conn == nil || conn.Err() != nil {
		return nil, offline
	}
	request, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(conn, cancel)
	defer stop()
	var raw json.RawMessage
	var err error
	if action == "poll" || action == "history.search" || action == "discussion.get" || action == "discussion.state" {
		raw, err = conn.peer.Call(request, action, data)
	} else {
		var in map[string]json.RawMessage
		if json.Unmarshal(data, &in) != nil || in == nil {
			return nil, invalid
		}
		in["assistantId"] = encode(r.cfg.ID)
		raw, err = conn.peer.Assistant(request, r.cfg.Version, action, encode(in))
	}
	if conn.Err() != nil {
		return nil, offline
	}
	return raw, err
}

func (r *run) mode(mode string) {
	r.c.update(func(s *Status) { s.Mode = mode })
}

func (r *run) queueReport(state, detail string) {
	if state != "rate" {
		r.work.Lock()
		defer r.work.Unlock()
	}
	r.report(state, detail)
}

func (r *run) report(state, detail string) {
	if r.ctx.Err() != nil {
		return
	}
	if state == "rate" {
		r.c.update(func(s *Status) { s.Detail = detail })
		return
	}
	if state == "idle" && (len(r.pending) > 0 || r.c.snapshot().WriterBusy) && r.lastErr != nil {
		state = "error"
	}
	if state == "error" && r.lastErr != nil {
		detail = r.lastErr.Error()
	}
	// Local turns occupy the desktop queue, but only group work reserves
	// the server's automatic reply channel and blocks proactive posts.
	groupBusy := state == "busy"
	if state == "local" {
		state = "busy"
	}
	if state != "busy" {
		if m, ok := r.model.(*codex.Runtime); ok {
			m.Close()
		}
		r.mode("")
		if state == "error" {
			r.eventError(errors.New(detail))
		}
		if r.online.Load() == nil && state == "idle" {
			detail = "群已断线，本机任务仍可执行"
		}
	}
	r.c.update(func(s *Status) {
		s.State, s.Detail = state, detail
		s.WriterBusy = state == "error" && r.lastErr == codex.ErrWriterBusy && s.Paused && s.Queued > 0 && s.Pending == 0
	})
	if r.groupBusy.Swap(groupBusy) != groupBusy {
		ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second)
		defer cancel()
		_, _ = r.call(ctx, "bot.busy", encode(map[string]bool{"busy": groupBusy}))
	}
}

func (r *run) authorized(ctx context.Context, batch []wake.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.revoking.Load() {
		return context.Canceled
	}
	if r.ctx.Err() != nil || len(batch) == 0 {
		return offline
	}
	rules := r.policy()
	members := rules.Members()
	for i, msg := range batch {
		if i > 0 && !wake.CanInsert(batch[0], msg) {
			return invalid
		}
		if !wake.Allowed(msg, rules, members) || !wake.OperationAllowed(msg, rules) {
			return errors.New("授权或点名身份发生变化，未发帖。")
		}
	}
	return nil
}

func (r *run) group(ctx context.Context, batch []wake.Message) ([][]string, error) {
	r.work.Lock()
	defer r.work.Unlock()
	if err := r.authorized(ctx, batch); err != nil {
		return nil, err
	}
	if err := r.checkDiscussion(ctx, batch); err != nil {
		return nil, err
	}
	// The classifier only needs the cited message, never file contents or
	// messages that arrived after the question.
	for i, m := range batch {
		if m.ReplyTo == "" || m.QuoteSummary != "" {
			continue
		}
		raw, err := r.call(ctx, "context.get", encode(map[string]string{"id": m.ID}))
		if err != nil {
			return nil, err
		}
		var page struct{ Quote *wake.Message }
		if json.Unmarshal(raw, &page) != nil || page.Quote == nil || page.Quote.ID != m.ReplyTo {
			return nil, invalid
		}
		quote := []rune(page.Quote.Text)
		batch[i].QuoteSummary = string(quote[:min(160, len(quote))])
	}
	job := newJob(ctx, "group", r.cfg, batch, nil)
	ans, err := r.ask(ctx, &job, task.GroupPrompt(batch), nil, false)
	if errors.Is(err, codex.ErrAccount) {
		r.lastErr = err
		if e := r.queue.Pause(true); e != nil {
			return nil, e
		}
		r.eventError(codex.ErrAccount)
	}
	// A classifier uses the same turn ledger as a response. Retain the
	// checkpoint on shutdown or a lost acknowledgement. Only a verified
	// rejection or terminal turn permits normal sequential fallback.
	if err != nil && job.ClientID != "" && !finalError(err) && !errors.Is(err, codex.ErrAccountRejected) {
		r.lastErr = err
		r.queue.Hold(true)
		return nil, err
	}
	if saveErr := r.forget(job); saveErr != nil {
		r.lastErr = saveErr
		r.queue.Hold(true)
		return nil, saveErr
	}
	if err != nil {
		return nil, err
	}
	return task.ParseGroups(ans.Text, batch)
}

// A paused discussion can be resumed or ended while this client is offline.
// Refresh those held messages before dispatch. Other states are checked at use.
func (r *run) syncDiscussions(conn *connection) {
	ms, _ := r.queue.Snapshot()
	seen := map[string]bool{}
	for _, m := range ms {
		if conn.Err() != nil || r.ctx.Err() != nil || r.online.Load() != conn {
			return
		}
		if m.DiscussionID == "" || seen[m.DiscussionID] || m.DiscussionState != "paused" {
			continue
		}
		seen[m.DiscussionID] = true
		err := r.checkDiscussion(r.ctx, []wake.Message{m})
		var changed *wake.DiscussionChange
		state := "active"
		if errors.As(err, &changed) {
			state = changed.State
		} else if err != nil {
			r.eventError(errors.New("未能核对讨论状态，相关任务保持暂停。"))
			continue
		}
		if err = r.queue.Discussion(m.DiscussionID, state); err != nil {
			r.eventError(err)
		}
	}
}

func (r *run) checkDiscussion(ctx context.Context, batch []wake.Message) error {
	for _, msg := range batch {
		if msg.DiscussionID == "" {
			continue
		}
		raw, err := r.call(ctx, "discussion.state", encode(map[string]string{"id": msg.ID}))
		if err != nil {
			return err
		}
		var d wake.DiscussionChange
		if json.Unmarshal(raw, &d) != nil || d.ID != msg.DiscussionID {
			return invalid
		}
		switch d.State {
		case "active":
		case "ended", "paused":
			return &d
		default:
			return invalid
		}
	}
	return nil
}

func (r *run) prepare(ctx context.Context, batch []wake.Message) (*task.Task, error) {
	if len(batch) == 0 {
		return nil, invalid
	}
	if err := r.authorized(ctx, batch); err != nil {
		return nil, err
	}
	m := batch[0]
	if m.Role == "local" {
		return task.PrepareLocal(ctx, r.cfg.Root, m, r.readAttachment)
	}
	if r.online.Load() == nil {
		return nil, offline
	}
	if err := r.checkDiscussion(ctx, batch); err != nil {
		return nil, err
	}
	return task.Prepare(ctx, r.cfg.Root, r.config().Name, batch, r.call)
}

func (r *run) reply(ctx context.Context, batch []wake.Message, _ *wake.Invite) (err error) {
	r.work.Lock()
	defer r.work.Unlock()
	defer func() {
		r.lastErr = err
		switch {
		case errors.Is(err, codex.ErrWriterBusy) && errors.Is(err, wake.ErrDeferred):
			r.lastErr = codex.ErrWriterBusy
		case errors.Is(err, codex.ErrAccount):
			r.lastErr = codex.ErrAccount
		case errors.Is(err, codex.ErrArchived):
			r.lastErr = codex.ErrArchived
		}
		r.finishProgress(err)
		r.recordFailure(batch, err)
	}()
	for _, m := range batch {
		r.includeProgress(m)
	}
	t, err := r.prepare(ctx, batch)
	if err != nil {
		if errors.Is(err, offline) {
			// Coordinate with attach: a new connection may already have replaced
			// the one that failed while this question was being prepared.
			r.input.Lock()
			if conn := r.online.Load(); conn == nil || conn.Err() != nil {
				r.queue.Connected(false)
			}
			r.input.Unlock()
			return wake.ErrOffline
		}
		return err
	}
	defer t.Close()
	kind := "reply"
	if batch[0].Role == "local" {
		kind = "local"
	}
	job := newJob(ctx, kind, r.cfg, batch, t.Invite)
	for _, m := range batch {
		r.inputEvent(m)
	}
	ans, err := r.ask(ctx, &job, t.Prompt, t, false)
	if err != nil {
		if errors.Is(err, codex.ErrAccountRejected) && job.ClientID != "" {
			if e := r.rejected(job); e != nil {
				return errors.Join(e, wake.ErrHold)
			}
			return errors.Join(err, wake.ErrDeferred)
		}
		if errors.Is(err, codex.ErrAccount) && job.ClientID != "" {
			if e := r.queue.Pause(true); e != nil {
				return errors.Join(e, wake.ErrHold)
			}
		}
		if finalError(err) {
			if e := r.forget(job); e != nil {
				return errors.Join(e, wake.ErrHold)
			}
		} else if job.ClientID != "" {
			return errors.Join(err, wake.ErrHold)
		} else if ctx.Err() == nil {
			return errors.Join(err, wake.ErrDeferred)
		}
		return err
	}
	if !r.matchesTurn(job, ans) {
		return errors.Join(codex.ErrMismatch, wake.ErrHold)
	}
	if kind == "local" {
		r.event(codex.Event{Kind: "localDone", Text: ans.Text})
		return r.forget(job)
	}
	r.showProgress("posting")
	if err = r.publish(ctx, &job, ans, t); err != nil {
		if errors.Is(err, offline) && job.Ready && !job.Attempted {
			r.event(codex.Event{Kind: "status", Text: "回复已保存，待群重连后核验。"})
			return nil
		}
		if len(r.pending) > 0 {
			return errors.Join(err, wake.ErrHold)
		}
	}
	return err
}
func (r *run) matchesTurn(job binding.Pending, ans codex.Answer) bool {
	return job.ThreadID == r.cfg.Thread && job.Version == r.cfg.Version && job.ClientID != "" && job.TurnID != "" && ans.TurnID == job.TurnID
}
func finalError(err error) bool {
	return errors.Is(err, codex.ErrMismatch) || errors.Is(err, codex.ErrFinal) || errors.Is(err, codex.ErrInterrupted)
}
