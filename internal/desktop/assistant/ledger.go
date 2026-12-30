package assistant

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"tongpin.local/lan/internal/protocol"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/task"
	"tongpin.local/lan/internal/desktop/wake"
)

var (
	saveFailed   = errors.New("保存任务进度失败，已停止投递。")
	checkReceipt = errors.New("回帖结果待核对，不会重复发送。")
)

func newJob(ctx context.Context, kind string, cfg binding.Config, batch []wake.Message, invite *wake.Invite) binding.Pending {

	return binding.Pending{
		Version: cfg.Version, Kind: kind, ThreadID: cfg.Thread, RequestID: protocol.ReplyID(cfg.ID, batch[0].ID),
		Messages: encode(batch), Invite: encode(invite),
	}
}

// Copy before committing. A failed disk replacement must not advance the
// in-memory checkpoint past what can be recovered after a crash.
func (r *run) commit(next []binding.Pending, blobs ...wake.Blob) error {
	r.journal.Lock()
	defer r.journal.Unlock()
	cfg := r.config()
	if r.c.remember {
		state := binding.State{Config: &cfg, Pending: next}
		if len(blobs) == 0 {
			if err := r.c.store.Save(r.c.account, state); err != nil {
				return saveFailed
			}
		} else {
			store, ok := r.c.store.(interface {
				SaveWithFiles(profile.Account, binding.State, []wake.Blob) error
			})
			if !ok || store.SaveWithFiles(r.c.account, state, blobs) != nil {
				return saveFailed
			}
		}
	}
	r.pending = next
	r.c.update(func(s *Status) { s.Pending = len(next) })
	return nil
}

func (r *run) save(job binding.Pending, blobs ...wake.Blob) error {
	if job.Version != r.cfg.Version || job.ThreadID != r.cfg.Thread || job.ClientID == "" {
		return invalid
	}
	next := slices.Clone(r.pending)
	for i, p := range next {
		if p.RequestID == job.RequestID || p.ClientID == job.ClientID {
			if job.ClientID != p.ClientID || job.RequestID != p.RequestID || job.Kind != p.Kind ||
				(p.TurnID != "" && job.TurnID != p.TurnID) || p.Attempted {
				return invalid
			}
			next[i] = job
			return r.commit(next, blobs...)
		}
	}
	return r.commit(append(next, job), blobs...)
}

func (r *run) forget(job binding.Pending) error {
	idx := slices.IndexFunc(r.pending, func(p binding.Pending) bool { return p.ClientID == job.ClientID && p.RequestID == job.RequestID })
	if idx < 0 {
		return nil
	}
	return r.commit(slices.Delete(slices.Clone(r.pending), idx, idx+1))
}

func (r *run) ask(ctx context.Context, job *binding.Pending, prompt string, current *task.Task, recovery bool) (codex.Answer, error) {
	if !recovery && !r.cfg.GroupTools {
		return codex.Answer{}, invalid
	}
	cfg := r.config()
	r.active = job
	r.activeKind.Store(job.Kind)
	var groupTurn string
	r.c.update(func(s *Status) {
		s.Target = job.Kind
		s.TaskToken = rand.Text()
		s.Mode = ""
		if recovery {
			s.Mode = "verify"
		}
		if job.Kind == "reply" && !recovery {
			s.GroupTurn = s.TaskToken
			groupTurn = s.GroupTurn
		}
	})
	defer func() {
		for _, t := range r.extra {
			t.Close()
		}
		r.extra = nil
		r.active = nil
		r.addition = nil
		r.activeKind.Store("")
		r.c.update(func(s *Status) { s.Target = ""; s.Waiting = ""; s.GroupTurn = ""; s.TaskToken = ""; s.Mode = "" })
	}()
	// Live tools run on a separate worker. Serialize their checkpoints with
	// prompt and steering acknowledgements, never with remote reads.
	var checkpoint sync.Mutex
	opts := codex.Options{GroupTurn: groupTurn, DeveloperInstructions: assistantInstructions(cfg), Settings: codex.Settings{Model: cfg.Model, Effort: cfg.Effort, Reviewer: cfg.Reviewer, Sandbox: cfg.Sandbox}, Mode: r.mode, Save: func(ref codex.TurnRef) error {
		checkpoint.Lock()
		defer checkpoint.Unlock()
		// The staged input belongs to this save even when validation or the disk write fails.
		addition := r.addition
		r.addition = nil
		if err := ctx.Err(); err != nil {
			return err
		}
		if ref.ThreadID != job.ThreadID || ref.ClientID == "" || (job.ClientID != "" && ref.ClientID != job.ClientID) {
			return codex.ErrMismatch
		}
		next := *job
		next.InputIDs = slices.Clone(ref.InputIDs)
		next.Queued = ref.Queued
		if addition != nil {
			var msgs []wake.Message
			if json.Unmarshal(next.Messages, &msgs) != nil {
				return invalid
			}
			next.Messages = encode(append(msgs, addition.msg))
		}
		next.ClientID, next.TurnID, next.StartedAt = ref.ClientID, ref.TurnID, ref.StartedAt
		if err := r.save(next); err != nil {
			return err
		}
		*job = next
		if addition != nil {
			addition.sent = true
			if current != nil && addition.msg.Role != "local" {
				current.Include(addition.task)
				r.includeProgress(addition.msg)
			}
			r.extra = append(r.extra, addition.task)
			r.inputEvent(addition.msg)
		}
		return nil
	}}
	if job.Kind == "reply" {
		opts.HasAttachments = func() bool {
			checkpoint.Lock()
			defer checkpoint.Unlock()
			return len(job.Outputs) > 0
		}
		if current != nil && !recovery {
			opts.Tool = r.groupTool(job, current, &checkpoint)
		}
	}
	// Ordinary group messages carry no local operation grant. Even if a
	// request was phrased unexpectedly, a direct turn cannot inherit the
	// owner's workspace-write policy or automatic reviewer.
	if (job.Kind == "reply" || job.Kind == "group") && !recovery {
		var inputs []wake.Message
		if job.Kind == "group" || json.Unmarshal(job.Messages, &inputs) != nil || len(inputs) != 1 || (inputs[0].Operation != "owner" && inputs[0].Operation != "approved") {
			opts.Settings.Sandbox = "readOnly"
			opts.Settings.Reviewer = "user"
		}
	}
	if recovery {
		opts.Previous = &codex.TurnRef{ThreadID: job.ThreadID, ClientID: job.ClientID, TurnID: job.TurnID, StartedAt: job.StartedAt, InputIDs: slices.Clone(job.InputIDs), Queued: job.Queued}
	} else if job.Kind == "local" {
		r.shares.setLocal(true)
		defer r.shares.setLocal(false)
	}
	if cfg.Import != "" && !recovery && job.Kind == "local" {
		prompt += codex.ImportHeader + cfg.Import
	}
	ans, err := r.model.Ask(ctx, job.ThreadID, prompt, opts)
	if err == nil && cfg.Import != "" && job.Kind == "local" {
		r.journal.Lock()
		defer r.journal.Unlock()
		next := r.config()
		next.Import = ""
		if r.c.remember && r.c.store.Save(r.c.account, binding.State{Config: &next, Pending: r.pending}) != nil {
			return codex.Answer{}, saveFailed
		}
		r.settings.Store(&next)
	}
	return ans, err
}

func (r *run) groupTool(job *binding.Pending, current *task.Task, checkpoint *sync.Mutex) codex.ToolHandler {
	return func(toolCtx context.Context, name string, raw json.RawMessage) (codex.ToolResult, error) {
		checkpoint.Lock()
		messages := job.Messages
		checkpoint.Unlock()
		var inputs []wake.Message
		if json.Unmarshal(messages, &inputs) != nil {
			return codex.ToolResult{}, invalid
		}
		inputs = slices.DeleteFunc(inputs, func(m wake.Message) bool { return m.Role == "local" })
		if err := r.authorized(toolCtx, inputs); err != nil {
			return codex.ToolResult{}, err
		}
		if name != "attach_file" && r.online.Load() != nil {
			if err := r.checkDiscussion(toolCtx, inputs); err != nil {
				return codex.ToolResult{}, err
			}
		}
		out, err := current.Tool(toolCtx, inputs, name, raw, func(file task.Attachment) error {
			checkpoint.Lock()
			defer checkpoint.Unlock()
			if err := r.authorized(toolCtx, inputs); err != nil {
				return err
			}
			return r.saveOutput(job, inputs[0].ID, file)
		})
		if err != nil {
			if name == "attach_file" {
				// Reconciliation must not accidentally post a partial reply.
				checkpoint.Lock()
				job.OutputFailed = true
				saveErr := r.save(*job)
				checkpoint.Unlock()
				return codex.ToolResult{Notice: "附件未通过校验或保存失败，整条回帖将被拦截。"}, errors.Join(err, saveErr)
			}
			return codex.ToolResult{}, err
		}
		if err = r.authorized(toolCtx, inputs); err != nil {
			return codex.ToolResult{}, err
		}
		return codex.ToolResult{Text: out.Text, ImageURL: out.ImageURL}, nil
	}
}

// Associate the immutable snapshot before acknowledging attach_file. Never
// re-open a model-provided path during publication or recovery.
func (r *run) saveOutput(job *binding.Pending, message string, f task.Attachment) error {
	if job.Kind != "reply" || job.TurnID == "" || job.OutputFailed || job.Ready || job.Attempted {
		return invalid
	}
	next := *job
	file := binding.Output{Name: f.Name, Size: len(f.Data)}
	blob := wake.Blob{Message: message, ID: outputID(len(job.Outputs)), Data: f.Data}
	if !r.c.remember {
		file.Data = f.Data
	}
	next.Outputs = append(slices.Clone(job.Outputs), file)
	if err := r.save(next, blob); err != nil {
		return err
	}
	job.Outputs = next.Outputs
	return nil
}

func (r *run) receipt(ctx context.Context, job binding.Pending) (bool, error) {
	raw, err := r.call(ctx, "receipt", encode(map[string]string{"requestId": job.RequestID}))
	if err != nil {
		return false, err
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false, nil
	}
	if !r.matches(raw, job) {
		return false, checkReceipt
	}
	return true, r.forget(job)
}

func (r *run) matches(raw json.RawMessage, job binding.Pending) bool {
	var post wake.Message
	return json.Unmarshal(raw, &post) == nil && post.ID != "" && post.Role == "bot" &&
		post.UID == r.rules.UID && post.RequestID == job.RequestID && post.ReplyTo != "" && protocol.ReplyID(r.cfg.ID, post.ReplyTo) == job.RequestID
}

func (r *run) recoverOne(ctx context.Context, job binding.Pending) error {
	if job.Version != r.cfg.Version || job.ThreadID != r.cfg.Thread {
		return invalid
	}
	var batch []wake.Message
	if json.Unmarshal(job.Messages, &batch) != nil || len(batch) == 0 {
		return invalid
	}
	if job.Kind == "group" && len(batch) < 2 {
		return r.forget(job)
	}
	if job.Kind == "reply" {
		found, err := r.receipt(ctx, job)
		if err != nil || found {
			return err
		}
		if job.Attempted {
			return checkReceipt
		}
		if err := r.authorized(ctx, batch); err != nil {
			if ctx.Err() != nil || r.ctx.Err() != nil {
				return err
			}
			return r.forget(job)
		}
		if job.Ready {
			return r.publish(ctx, &job, codex.Answer{TurnID: job.TurnID, Text: job.Answer}, nil)
		}
	}
	ans, err := r.ask(ctx, &job, "", nil, true)
	if err != nil {
		if errors.Is(err, codex.ErrAccount) {
			_ = r.queue.Pause(true)
		}
		if finalError(err) {
			if e := r.forget(job); e != nil {
				return e
			}
			if job.Kind == "group" {
				r.queue.RestoreGroups(batch, nil)
			} else {
				r.recordFailure(batch, err)
			}
		}
		return err
	}
	if !r.matchesTurn(job, ans) {
		return codex.ErrMismatch
	}
	if job.Kind == "group" {
		plan, _ := task.ParseGroups(ans.Text, batch)
		r.queue.RestoreGroups(batch, plan)
		return r.forget(job)
	}
	if job.Kind == "local" {
		r.event(codex.Event{Kind: "localDone", Text: ans.Text})
		return r.forget(job)
	}
	return r.publish(ctx, &job, ans, nil)
}

func (r *run) reconcile() {
	r.lastErr = nil
	for _, job := range slices.Clone(r.pending) {
		if r.ctx.Err() != nil {
			return
		}
		if err := r.recoverOne(r.ctx, job); err != nil {
			r.lastErr = err
		}
	}
}

func (r *run) review() error {
	if !r.work.TryLock() {
		return errors.New("正在处理点名，请稍后再核对。")
	}
	// A read-back may wait on the original turn indefinitely. Do not block
	// the control channel, in particular shutdown or disable, while it runs.
	if slices.ContainsFunc(r.pending, func(p binding.Pending) bool { return !p.Attempted }) {
		r.recovering.Add(1)
		go func() {
			defer r.recovering.Done()
			defer r.work.Unlock()
			r.finishReview()
		}()
		return nil
	}
	defer r.work.Unlock()
	return r.finishReview()
}
func (r *run) finishReview() error {
	r.report("busy", "正在核对上次任务与回帖")
	r.reconcile()
	if r.lastErr == nil {
		r.report("idle", "已核对上次任务，等待群内点名")
	} else {
		r.report("error", "上次任务无法确认，请核对原记录。")
	}
	r.queue.Hold(!r.cfg.GroupTools || len(r.pending) > 0)
	if !r.cfg.GroupTools && len(r.pending) == 0 {
		r.c.wake()
	}
	return r.lastErr
}

// publish is the only path that can call send. The post intent is durable
// before the request, and an uncertain result only allows receipt lookups.
func (r *run) publish(ctx context.Context, job *binding.Pending, result codex.Answer, t *task.Task) error {
	var batch []wake.Message
	var invite *wake.Invite
	if job.Attempted || job.ClientID == "" || job.TurnID == "" || job.TurnID != result.TurnID ||
		job.Kind != "reply" || job.Version != r.cfg.Version || job.ThreadID != r.cfg.Thread ||
		json.Unmarshal(job.Messages, &batch) != nil || len(batch) == 0 || protocol.ReplyID(r.cfg.ID, batch[0].ID) != job.RequestID ||
		(len(job.Invite) > 0 && json.Unmarshal(job.Invite, &invite) != nil) {
		return codex.ErrMismatch
	}
	if job.OutputFailed {
		return errors.Join(errors.New("回帖附件校验或保存失败，已拦截整条回复。"), r.forget(*job))
	}
	names := make([]string, len(job.Outputs))
	for i, f := range job.Outputs {
		names[i] = f.Name
	}
	answer, err := task.Reply(result.Text, names)
	if err != nil {
		_ = r.forget(*job)
		return err
	}
	if err = r.authorized(ctx, batch); err != nil {
		if ctx.Err() == nil && r.ctx.Err() == nil {
			_ = r.forget(*job)
		}
		return err
	}
	if !job.Ready {
		next := *job
		next.Answer = answer.Text
		next.Ready = true
		if err = r.save(next); err != nil {
			return err
		}
		*job = next
	}
	if t != nil {
		r.event(codex.Event{Kind: "answer", Text: answer.Text})

		found, err := r.receipt(ctx, *job)
		if err != nil || found {
			return err
		}
	}
	var files []string
	if len(answer.Files) > 0 {
		var docs []task.Attachment
		for n, f := range job.Outputs {
			data := f.Data
			if r.c.remember {
				data, err = r.readAttachment(batch[0].ID, outputID(n))
			}
			if err != nil || len(data) != f.Size {
				return errors.New("无法验证原附件快照，已保留任务并拦截整条回复。")
			}
			docs = append(docs, task.Attachment{Name: f.Name, Data: data})
		}
		files, err = task.Share(ctx, r.call, answer.Text, docs)
		if err != nil {
			return err
		}
	}
	cleanup := true
	defer func() {
		if len(files) > 0 && cleanup {
			task.Drop(r.ctx, r.call, files)
		}
	}()
	if err = r.authorized(ctx, batch); err != nil {
		return err
	}
	members := r.rules.Members()
	text := wake.PrepareReply(answer.Text, r.config().Name, invite, members)
	targets := []map[string]string{}
	tags := wake.Mentions(text)
	for _, m := range members {
		if m.Role == "bot" && m.UID != r.rules.UID && slices.Contains(tags, m.Name) {
			targets = append(targets, map[string]string{"uid": m.UID, "name": m.Name})
		}
	}
	ids := make([]string, 0, len(batch))
	for _, msg := range batch {
		if msg.Role != "local" {
			ids = append(ids, msg.ID)
		}
	}
	data := encode(map[string]any{"requestId": job.RequestID, "replyTo": batch[0].ID, "questionIds": ids,
		"text": text, "files": files, "targets": targets})
	next := *job
	next.Attempted, next.Files = true, files
	if err = r.save(next); err != nil {
		return err
	}
	*job = next
	if err = ctx.Err(); err != nil {
		return err
	}
	raw, err := r.call(ctx, "send", data)
	var known *client.Error
	if errors.As(err, &known) && known.Code != "unknown" && known.Code != "offline" {
		_ = r.forget(*job)
		return err
	}
	cleanup = false
	if err == nil && r.matches(raw, *job) {
		return r.forget(*job)
	}
	if found, err := r.receipt(ctx, *job); found {
		return err
	}
	return checkReceipt
}
