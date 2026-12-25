package assistant

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/share"
	"tongpin.local/lan/internal/desktop/task"
	"tongpin.local/lan/internal/desktop/wake"
)

var (
	shareExpired   = errors.New("任务已结束或群聊绑定已变更，本次未发送。")
	shareBusy      = errors.New("正在处理群内点名或其他分享，本次未发送。")
	shareCancelled = errors.New("已取消发送。")
)

// A plan lives only on the connection that issued it. A nil cancel function
// means the task has not started its one permitted upload yet.
type shares struct {
	scope   string
	mu      sync.Mutex
	plans   map[string]context.CancelFunc
	localMu sync.Mutex
	local   bool
}

// Called with work held. Closing this window waits for an admitted upload
// before releasing work to the next turn. Either lock protects reads.
func (s *shares) setLocal(active bool) {
	s.localMu.Lock()
	s.local = active
	s.localMu.Unlock()
}

// An idle share reserves work as before. During a live local turn, the
// worker already holds work, so serialize its shares separately.
func (r *run) lockShare() (func(), error) {
	if r.work.TryLock() {
		if r.queue.Busy() || r.groupBusy.Load() {
			r.work.Unlock()
			return nil, shareBusy
		}
		return r.work.Unlock, nil
	}
	s := &r.shares
	if s.localMu.TryLock() {
		if s.local {
			return s.localMu.Unlock, nil
		}
		s.localMu.Unlock()
	}
	return nil, shareBusy
}

func (s *shares) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scope
}
func (s *shares) rotate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cancel := range s.plans {
		if cancel != nil {
			cancel()
		}
	}
	s.plans = nil
	s.scope = rand.Text()
}

func (s *shares) plan() (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.plans) >= 256 {
		return nil, errors.New("待完成的分享任务过多，请先取消不再需要的任务。")
	}
	if s.plans == nil {
		s.plans = make(map[string]context.CancelFunc)
	}
	id := rand.Text()
	s.plans[id] = nil
	return map[string]any{"task": id}, nil
}

func (s *shares) begin(id string, cancel context.CancelFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, ok := s.plans[id]; !ok || previous != nil {
		return false
	}
	s.plans[id] = cancel
	return true
}

// Cancellation and the final send compete for the same entry. After the
// publish decision cancellation must never promise that nothing was sent.
func (s *shares) finish(id string, revoke bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cancel, ok := s.plans[id]
	delete(s.plans, id)
	if revoke && cancel != nil {
		cancel()
	}
	return ok
}

func (c *Controller) Share(parent context.Context, req share.Request, read share.ReadFiles) (any, error) {
	c.link.Lock()
	r := c.current
	c.link.Unlock()
	if r == nil || r.ctx.Err() != nil || !r.cfg.Managed || r.cfg.Thread != req.Thread {
		return nil, errors.New("当前会话未绑定已启用的项目助手。")
	}
	root, err := os.Stat(r.cfg.Root)
	cwd, other := os.Stat(req.CWD)
	if err != nil || other != nil || !root.IsDir() || !os.SameFile(root, cwd) {
		return nil, errors.New("请在已绑定助手会话的原工作目录下操作。")
	}
	r.input.Lock()
	queue := r.queue
	r.input.Unlock()
	if queue == nil {
		return nil, offline
	}
	s := &r.shares
	scope := s.current()
	if req.Scope != "" && req.Scope != scope {
		return nil, shareExpired
	}
	if req.Op == "cancel" {
		if !s.finish(req.Task, true) {
			return nil, shareExpired
		}
		return map[string]any{"cancelled": true}, nil
	}
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	stop := context.AfterFunc(parent, cancel)
	defer stop()
	if req.Task != "" {
		if req.Op != "send" || !s.begin(req.Task, cancel) {
			return nil, shareExpired
		}
		defer s.finish(req.Task, false)
	}
	if req.Op != "list" {
		unlock, err := r.lockShare()
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	var snapshot struct {
		UID, RoomID, Bot, Title string
		Members                 []wake.Member
	}
	raw, err := r.call(ctx, "poll", encode(map[string]int{"limit": 1}))
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(raw, &snapshot) != nil || snapshot.UID != c.account.MemberID || snapshot.RoomID != c.account.RoomID || !slices.ContainsFunc(snapshot.Members, func(m wake.Member) bool { return m.Role == "bot" && m.UID == r.rules.UID && m.Name == r.config().Name }) {
		return nil, shareExpired
	}
	if s.current() != scope {
		return nil, shareExpired
	}
	switch req.Op {
	case "list":
		cards, _ := wake.Discussion(wake.Message{}, r.config().Name, snapshot.Members)
		return map[string]any{"scope": scope, "room": snapshot.Title, "self": r.config().Name, "assistants": cards.Assistants}, nil
	case "plan":
		if req.Scope == "" || ctx.Err() != nil {
			return nil, shareExpired
		}
		return s.plan()
	case "send":
		req.Scope = scope
		return r.sendShare(ctx, req, snapshot.Title, snapshot.Members, read)
	}
	return nil, invalid
}

func prepareShare(req share.Request, self string, members []wake.Member) (string, []map[string]string, error) {
	text := strings.TrimSpace(req.Text)
	if req.Failure != "" {
		text = "任务失败：" + strings.TrimSpace(req.Failure)
	}
	tags := wake.Mentions(text)
	var prefix []string
	for _, alias := range req.To {
		invite := wake.ResolveAssistant(alias, self, members)
		if invite.Error != "" {
			return "", nil, errors.New(invite.Error + "。")
		}
		if !slices.Contains(tags, invite.Name) {
			prefix = append(prefix, "@"+invite.Name)
			tags = append(tags, invite.Name)
		}
	}
	if slices.Contains(tags, self) {
		return "", nil, errors.New("助手不能点名自己。")
	}
	body := strings.TrimSpace(strings.Join(append(prefix, text), " "))
	if len(utf16.Encode([]rune(body))) > 4000 {
		return "", nil, errors.New("正文和点名合计不能超过 4000 个字符。")
	}
	var targets []map[string]string
	for _, m := range members {
		if m.Role == "bot" && slices.Contains(tags, m.Name) {
			targets = append(targets, map[string]string{"uid": m.UID, "name": m.Name})
		}
	}
	return body, targets, nil
}

func (r *run) sendShare(ctx context.Context, req share.Request, title string, members []wake.Member, read share.ReadFiles) (any, error) {
	text, targets, err := prepareShare(req, r.config().Name, members)
	if err != nil {
		return nil, err
	}
	var docs []task.Attachment
	if req.Count > 0 {
		docs, err = read(ctx)
		if err != nil {
			return nil, err
		}
		if len(docs) != req.Count {
			return nil, invalid
		}
	}
	if ctx.Err() != nil {
		return nil, shareCancelled
	}
	files, err := task.Share(ctx, r.call, text, docs)
	if err != nil {
		if ctx.Err() != nil {
			return nil, shareCancelled
		}
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup && len(files) > 0 {
			task.Drop(context.WithoutCancel(r.ctx), r.call, files)
		}
	}()
	if req.Scope != "" && req.Scope != r.shares.current() {
		return nil, shareExpired
	}
	if r.queue.Busy() && !r.shares.local {
		return nil, shareBusy
	}
	if ctx.Err() != nil || req.Task != "" && !r.shares.finish(req.Task, false) {
		return nil, shareCancelled
	}
	id := "share-" + rand.Text()
	raw, err := r.call(ctx, "send", encode(map[string]any{"proactive": true, "requestId": id, "text": text, "files": files, "targets": targets}))
	var known *client.Error
	if errors.As(err, &known) && known.Code != "unknown" && known.Code != "offline" {
		return nil, err
	}
	cleanup = false
	match := func(raw json.RawMessage) string {
		var post wake.Message
		if json.Unmarshal(raw, &post) != nil || post.Role != "bot" || post.UID != r.rules.UID || post.From != r.config().Name || post.ReplyTo != "" || post.Text != text || post.RequestID != id || len(post.Files) != len(files) {
			return ""
		}
		for i, f := range post.Files {
			if f.ID != files[i] {
				return ""
			}
		}
		return post.ID
	}
	posted := match(raw)
	if posted == "" {
		raw, _ = r.call(ctx, "receipt", encode(map[string]string{"requestId": id}))
		posted = match(raw)
	}
	if posted == "" {
		return nil, checkReceipt
	}
	return map[string]any{"sent": true, "from": r.config().Name, "room": title, "id": posted}, nil
}
