package assistant

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/privacy"
	"tongpin.local/lan/internal/desktop/share"
	"tongpin.local/lan/internal/desktop/task"
	"tongpin.local/lan/internal/desktop/wake"
)

// The live window can be destroyed and recreated. Rehydrate unresolved
// requests from the worker, never from a previous connection's history.
type studio struct {
	mu      sync.Mutex
	events  []codex.Event
	prompts []codex.Event
}

func (s *studio) snapshot() ([]codex.Event, []codex.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events), slices.Clone(s.prompts)
}
func (s *studio) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = nil
	s.prompts = nil
}
func (s *studio) append(e codex.Event) string {
	s.mu.Lock()
	defer s.mu.Unlock()
event:
	switch e.Kind {
	case "approval", "question":
		s.prompts = append(s.prompts, e)
	case "resolved":
		s.prompts = slices.DeleteFunc(s.prompts, func(p codex.Event) bool { return p.ID == e.ID })
	default:
		if e.Kind == "tool" {
			for i := len(s.events) - 1; i >= 0; i-- {
				prev := s.events[i]
				if prev.Kind == "input" {
					break
				}
				if prev.Kind == "tool" && prev.ID == e.ID {
					s.events[i] = e
					break event
				}
			}
		}
		n := len(s.events)
		if n > 0 && (e.Kind == "text" || e.Kind == "output" || e.Kind == "summary") && s.events[n-1].Kind == e.Kind && s.events[n-1].ID == e.ID && len(s.events[n-1].Text)+len(e.Text) <= 64000 {
			s.events[n-1].Text += e.Text
			if e.Kind == "summary" && privacy.Credential.MatchString(s.events[n-1].Text) {
				s.events[n-1].Text = "（含疑似凭据，内容已隐藏）"
			}
		} else {
			s.events = append(s.events, e)
			if len(s.events) > 350 {
				s.events = slices.Delete(s.events, 0, len(s.events)-350)
			}
		}
	}
	if len(s.prompts) > 0 {
		return s.prompts[0].Kind
	}
	return ""
}

func (r *run) event(e codex.Event) {
	if r.ctx.Err() != nil && e.Kind != "resolved" {
		return
	}
	if e.Kind == "progress" {
		r.showProgress(e.Method)
		return
	}
	waiting := r.c.studio.append(e)
	if waiting != "" {
		r.showProgress("approval")
	} else if e.Kind == "resolved" {
		r.showProgress("running")
	}
	if e.Kind == "question" || e.Kind == "approval" || e.Kind == "resolved" {
		r.c.update(func(s *Status) { s.Waiting = waiting })
	}
	if f := r.c.hooks.Event; f != nil {
		f(e.Kind)
	}
}
func (r *run) eventError(err error) {
	if err != nil {
		r.event(codex.Event{Kind: "error", Text: err.Error()})
	}
}
func (r *run) inputEvent(m wake.Message) {
	detail := m.From
	if m.Role == "local" {
		detail = "本机"
	}
	for _, f := range m.Files {
		detail += " · " + f.Name
	}
	r.event(codex.Event{Kind: "input", ID: m.ID, Text: m.Text, Detail: detail})
}

type attachments interface {
	Attachment(string, string) ([]byte, error)
}

func outputID(n int) string { return fmt.Sprintf("output-%d", n) }
func (r *run) readAttachment(message, id string) ([]byte, error) {
	if s, ok := r.c.store.(attachments); ok {
		return s.Attachment(message, id)
	}
	return nil, invalid
}

type localFile struct {
	Name, Type string
	Data       []byte
}

func localMessage(in request) (wake.Message, []wake.Blob, error) {
	m := wake.Message{ID: "local-" + rand.Text(), Kind: "message", TS: time.Now().UnixMilli(), Role: "local", From: "本人", Text: strings.TrimSpace(in.Text)}
	var files []wake.Blob
	left := 50 << 20
	if len(in.Files) > 6 || len(in.Text) > 1<<20 || m.Text == "" && len(in.Files) == 0 {
		return m, nil, invalid
	}
	for _, f := range in.Files {
		left -= len(f.Data)
		if left < 0 || len(f.Name) > 512 || f.Name == "" || strings.ContainsAny(f.Name, "/\\:\x00\r\n") {
			return m, nil, errors.New("请使用有效的附件名，合计不超过 50 MiB。")
		}
		id := rand.Text()
		m.Files = append(m.Files, wake.File{ID: id, Name: f.Name, Size: int64(len(f.Data)), Type: f.Type})
		files = append(files, wake.Blob{Message: m.ID, ID: id, Data: f.Data})
	}
	return m, files, nil
}

type insertion struct {
	msg  wake.Message
	task *task.Task
	sent bool
}

// The callback and Options.Save execute on the same worker as session/prompt.
// Once recorded, an unacknowledged steer must never become a second turn.
func (r *run) steer(ctx context.Context, rt *codex.Runtime, in request) (err error) {
	turn := rt.DirectTurn()
	if turn == "" {
		return codex.ErrInactive
	}
	target, _ := r.activeKind.Load().(string)
	if in.TaskToken != "" && r.c.snapshot().TaskToken != in.TaskToken {
		return codex.ErrInactive
	}
	if in.GroupTurn != "" && (target != "reply" || r.c.snapshot().GroupTurn != in.GroupTurn) {
		return errors.New("当前群任务已变化，请核对后重新提交。")
	}
	if target != "local" && target != "reply" {
		return codex.ErrInactive
	}
	var m wake.Message
	var files []wake.Blob
	var release func(bool) error
	if in.ID != "" {
		if in.GroupTurn != "" {
			m, release, err = r.queue.ClaimGroup(in.ID)
		} else {
			m, release, err = r.queue.Claim(in.ID)
		}
	} else {
		m, files, err = localMessage(in)
	}
	if err != nil {
		return err
	}
	add := &insertion{msg: m}
	defer func() {
		if !add.sent && add.task != nil {
			add.task.Close()
		}
		if release != nil {
			var change *wake.DiscussionChange
			if errors.As(err, &change) {
				err = errors.Join(err, r.queue.Discussion(change.ID, change.State))
			}
			err = errors.Join(err, release(add.sent))
		}
	}()
	if m.Role != "local" && target != "reply" {
		return errors.New("群问题只能插入同一助手的群任务。")
	}
	if len(files) > 0 {
		add.task, err = task.PrepareLocal(r.ctx, r.cfg.Root, m, func(_, id string) ([]byte, error) {
			for _, f := range files {
				if f.ID == id {
					return f.Data, nil
				}
			}
			return nil, invalid
		})
	} else {
		add.task, err = r.prepare(r.ctx, []wake.Message{m})
	}
	if err != nil {
		return err
	}
	text := add.task.Prompt
	if m.Role != "local" {
		text = "[追加 source=" + m.Cursor + "]\n" + text
	}
	return rt.Steer(ctx, text, func(id string) error {
		if r.active == nil || r.active.Kind != target || r.active.TurnID != turn {
			return codex.ErrInactive
		}
		if m.Role != "local" {
			var batch []wake.Message
			if json.Unmarshal(r.active.Messages, &batch) != nil || len(batch) == 0 || !wake.CanInsert(batch[0], m) {
				return errors.New("不能把不同授权范围的任务插入同一轮。")
			}
		}
		if err := r.authorized(ctx, []wake.Message{m}); err != nil {
			return err
		}
		if err := r.checkDiscussion(ctx, []wake.Message{m}); err != nil {
			return err
		}
		r.addition = add
		return nil
	})
}

func (c *Controller) details() any {
	events, prompts := c.studio.snapshot()
	var queue []wake.Message
	status := c.snapshot()
	if r := c.worker(); r != nil {
		queue, status.Paused = r.queue.Snapshot()
		status.Queued = len(queue)
		for i := range queue {
			queue[i].Assistants = nil
		}
	}
	return map[string]any{"status": status, "queue": queue, "events": events, "prompts": prompts}
}

// Group cards require a live request on this assistant's own connection.
// Private history, local tasks and tool output stay in studio.
func (c *Controller) groupView() any {
	status := c.snapshot()
	var active, queue []wake.Message
	var prompts []codex.Event
	if r := c.worker(); r != nil {
		active, queue, status.Paused = r.queue.GroupSnapshot()
		if rt, ok := r.model.(*codex.Runtime); ok && len(active) > 0 && status.Target == "reply" && status.GroupTurn != "" {
			c.studio.mu.Lock()
			prompts = slices.Clone(c.studio.prompts)
			c.studio.mu.Unlock()
			prompts = slices.DeleteFunc(prompts, func(p codex.Event) bool {
				return !rt.CanRespondToGroup(status.GroupTurn, p.ID)
			})
			if current := c.snapshot(); current.GroupTurn != status.GroupTurn || current.Target != "reply" {
				prompts = nil
				status.GroupTurn = ""
			}
		} else {
			status.GroupTurn = ""
		}
	}
	status.Queued = len(queue)
	status.Detail = ""
	status.TaskToken = ""
	if len(prompts) == 0 {
		if status.Mode != "direct" {
			status.GroupTurn = ""
		}
		status.Waiting = ""
	}
	return map[string]any{"status": status, "active": active, "queue": queue, "prompts": prompts}
}

func (c *Controller) control(op string, in request) (any, error) {
	if op == "failures" || op == "clearFailures" {
		store, ok := c.store.(results)
		if !ok {
			return nil, invalid
		}
		if op == "clearFailures" {
			return nil, store.ClearFailures()
		}
		return store.Failures()
	}
	if op == "groupView" {
		return c.groupView(), nil
	}
	if op == "studio" {
		return c.details(), nil
	}
	r := c.worker()
	if r == nil || r.ctx.Err() != nil {
		return nil, errors.New("请先启用此助手。")
	}
	var err error
	q := r.queue
	switch op {
	case "groupMove":
		err = q.MoveGroup(in.ID, in.Anchor, in.Position)
	case "groupCancel", "rejectOperation":
		err = q.RemoveGroup(in.ID, op == "rejectOperation")
		if err == nil {
			r.queuedProgress(in.ID, "cancelled")
		}
	case "approveOperation":
		err = q.ApproveOperation(in.ID)
		if err == nil {
			r.queuedProgress(in.ID, "queued")
		}
	case "pause":
		err = q.Pause(in.Paused)
	case "cancel":
		if in.ID == "" {
			return nil, invalid
		}
		err = q.Remove(in.ID)
		if err == nil {
			r.queuedProgress(in.ID, "cancelled")
		}
	case "clear":
		before, _ := q.Snapshot()
		err = q.Remove("")
		if err == nil {
			for _, m := range before {
				if m.Role != "local" {
					r.queuedProgress(m.ID, "cancelled")
				}
			}
		}
	case "move":
		err = q.Move(in.ID, in.Position)
	case "edit":
		err = q.Edit(in.ID, in.Text)
	case "local":
		m, files, e := localMessage(in)
		if e != nil {
			return nil, e
		}
		if len(files) > 0 && r.rules.Storage == nil {
			return nil, saveFailed
		}
		err = q.Local(m, files)
	case "share":
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		defer cancel()
		unlock, err := r.lockShare()
		if err != nil {
			return nil, err
		}
		defer unlock()
		return r.sendShare(ctx, share.Request{Text: in.Text, Scope: r.shares.current()}, "本群", r.rules.Members(), nil)
	case "resume":
		if !r.work.TryLock() {
			return nil, shareBusy
		}
		if !r.cfg.GroupTools || len(r.pending) > 0 {
			r.work.Unlock()
			return nil, checkReceipt
		}
		r.work.Unlock()
		q.Hold(false)
		err = q.Pause(false)
	default:
		rt, ok := r.model.(*codex.Runtime)
		if !ok {
			return nil, codex.ErrInactive
		}
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		defer cancel()
		turn := rt.DirectTurn()
		status := c.snapshot()
		if op == "groupRespond" || op == "groupStop" || op == "groupSteer" {
			allowed := status.Mode == "direct" && turn != ""
			if op == "groupRespond" {
				allowed = rt.CanRespondToGroup(in.GroupTurn, in.ID)
			}
			if in.GroupTurn == "" || status.GroupTurn != in.GroupTurn || status.Target != "reply" || !allowed {
				return nil, errors.New("当前群任务已变化，请核对后重新提交。")
			}
		} else if in.TaskToken != "" && in.TaskToken != status.TaskToken {
			return nil, codex.ErrInactive
		}
		switch op {
		case "respond", "groupRespond":
			err = rt.Respond(ctx, in.ID, in.Decision, in.Answers)
		case "groupSteer":
			if len(in.Files) > 0 || (in.ID == "") == (strings.TrimSpace(in.Text) == "") {
				return nil, invalid
			}
			if in.ID == "" {
				fields := strings.Fields(in.Text)
				if len(fields) < 2 || fields[0] != "@"+status.Name || len(wake.Mentions(in.Text)) != 1 {
					return nil, errors.New("插入时请只点名当前助手。")
				}
				in.Text = "本人从本群补充当前任务，保持原回复目标和授权范围，回复全群可见。\n" + in.Text
			}
			err = r.steer(ctx, rt, in)
		case "steer":
			err = r.steer(ctx, rt, in)
		case "stop", "groupStop":
			if turn == "" {
				return nil, codex.ErrInactive
			}
			if in.Paused && op == "stop" {
				if err = q.Pause(true); err != nil {
					return nil, err
				}
			}
			err = rt.InterruptTurn(ctx, turn)
		default:
			return nil, invalid
		}
	}
	return c.snapshot(), err
}

func (c *Controller) catalog(op string, in request) (any, error) {
	c.op.Lock()
	if err := c.load(); err != nil {
		c.op.Unlock()
		return nil, err
	}
	current := c.config()
	if current == nil {
		c.op.Unlock()
		return nil, invalid
	}
	cfg := *current
	c.op.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, time.Minute)
	defer cancel()
	model, err := c.openModel(ctx, &cfg)
	if err != nil {
		return nil, err
	}
	if op == "models" {
		return model.Models(ctx)
	}
	if !cfg.Managed {
		return nil, invalid
	}
	return model.History(ctx, cfg.Thread, in.Cursor)
}
