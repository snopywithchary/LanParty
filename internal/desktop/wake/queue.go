package wake

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"tongpin.local/lan/internal/protocol"
	"unicode/utf8"
)

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func memberMatches(members []Member, uid, name, role, by string) bool {
	return slices.ContainsFunc(members, func(m Member) bool {
		return m.UID == uid && m.Name == name && m.Role == role && m.By == by
	})
}

// Eligible checks a server-supplied message again without consuming a rate
// slot. An offline human can still receive an answer to an accepted question.
// Invitations and bot identity are bound to the roster at the question.
func Eligible(msg Message, cfg Config, members []Member) bool {
	now := cfg.now().UnixMilli()
	window := (5 * time.Minute).Milliseconds()
	if msg.TS <= 0 || msg.TS < now-window || msg.TS > now+window || msg.DiscussionState == "ended" {
		return false
	}
	return permitted(msg, cfg, members)
}

// Allowed preserves the card addressed at admission. Recheck the grant but
// never expire a queued message because it waited for another turn.
func Allowed(msg Message, cfg Config, members []Member) bool {
	if msg.Role == "local" {
		return true
	}
	for _, m := range msg.Assistants {
		if m.UID == cfg.UID && m.Role == "bot" {
			cfg.Name = m.Name
			break
		}
	}
	return permitted(msg, cfg, members)
}
func permitted(msg Message, cfg Config, members []Member) bool {
	if msg.Kind != "message" || msg.ID == "" || msg.UID == "" || msg.From == "" || msg.From == cfg.Name || msg.UID == cfg.UID || cfg.Name == "" || cfg.UID == "" || !utf8.ValidString(msg.Text) || units(msg.Text) > 4000 {
		return false
	}
	sender := msg.UID
	switch msg.Role {
	case "human":
		if msg.By != "" {
			return false
		}
	case "bot":
		owner, ok := protocol.AssistantOwner(msg.UID)
		if !ok || owner == "" || msg.By == "" {
			return false
		}
		roster := msg.Assistants
		if roster == nil {
			roster = members
		}
		if !memberMatches(roster, msg.UID, msg.From, "bot", msg.By) {
			return false
		}
		sender = owner
	default:
		return false
	}
	owner, _ := protocol.AssistantOwner(cfg.UID)
	if !cfg.AllMembers && !slices.Contains(cfg.Allow, sender) && !(msg.Role == "bot" && owner == sender) {
		return false
	}
	if !slices.Contains(Mentions(msg.Text), cfg.Name) {
		return false
	}
	if msg.Assistants != nil && !slices.ContainsFunc(msg.Assistants, func(m Member) bool { return m.Role == "bot" && m.Name == cfg.Name && m.UID == cfg.UID }) {
		return false
	}
	return cfg.Authorized == nil || cfg.Authorized(msg)
}

type entry struct {
	msg       Message
	delayed   bool
	cohort    string
	inserting bool
}

// RateLimit belongs to an assistant. Replacing its subscription must not
// reset the rolling minute of accepted human requests.
type RateLimit struct {
	mu    sync.Mutex
	human []time.Time
}

func (r *RateLimit) take(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	cut := now.Add(-time.Minute)
	r.human = slices.DeleteFunc(r.human, func(t time.Time) bool { return !t.After(cut) })
	if len(r.human) >= 6 {
		return false
	}
	r.human = append(r.human, now)
	return true
}

type Queue struct {
	cfg                         Config
	ctx                         context.Context
	cancel                      context.CancelFunc
	mu                          sync.Mutex
	pending                     []entry
	active                      []Message
	seen                        map[string]bool
	recent                      []string
	busy, paused, offline, held bool
	done                        chan struct{}
}

func New(parent context.Context, cfg Config) *Queue {
	ctx, cancel := context.WithCancel(parent)
	cfg.Allow = slices.Clone(cfg.Allow)
	if cfg.Rate == nil {
		cfg.Rate = &RateLimit{}
	}
	return &Queue{cfg: cfg, ctx: ctx, cancel: cancel, seen: make(map[string]bool)}
}
func (q *Queue) policy() Config {
	if q.cfg.Policy != nil {
		return q.cfg.Policy()
	}
	return q.cfg
}
func (q *Queue) Restore(held bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.held = held
	if q.cfg.Storage != nil {
		ms, paused, err := q.cfg.Storage.LoadQueue()
		if err != nil {
			return err
		}
		q.paused = paused
		for _, m := range ms {
			q.remember(m.ID)
			q.pending = append(q.pending, entry{msg: m, delayed: true})
		}
	}
	q.start()
	return nil
}

// CancelIfIdle closes admission under the same lock used by group and local
// submissions. Work accepted while a replacement session was being checked
// must remain on this queue.
func (q *Queue) CancelIfIdle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.busy || len(q.pending) != 0 || len(q.active) != 0 {
		return false
	}
	q.cancel()
	return true
}

func (q *Queue) Cancel() { q.cancel() }
func (q *Queue) Wait() {
	q.mu.Lock()
	done := q.done
	q.mu.Unlock()
	if done != nil {
		<-done
	}
}
func (q *Queue) Busy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.busy
}
func (q *Queue) report(state, detail string) {
	if q.cfg.Report != nil && q.ctx.Err() == nil {
		q.cfg.Report(state, detail)
	}
}
func (q *Queue) remember(id string) {
	q.seen[id] = true
	q.recent = append(q.recent, id)
	if len(q.recent) > 4096 {
		delete(q.seen, q.recent[0])
		q.recent = q.recent[1:]
	}
}

// Accept is only for live, authenticated group events. History, reconnect
// replay and local inputs never enter via this boundary.
func (q *Queue) Accept(msg Message, live bool) bool {
	if !live || q.ctx.Err() != nil || q.cfg.Run == nil || q.cfg.Members == nil {
		return false
	}
	members := q.cfg.Members()
	if !memberMatches(members, msg.UID, msg.From, msg.Role, msg.By) {
		return false
	}
	if msg.Assistants == nil {
		msg.Assistants = []Member{}
		for _, m := range members {
			if m.Role == "bot" {
				msg.Assistants = append(msg.Assistants, m)
			}
		}
	} else {
		msg.Assistants = slices.Clone(msg.Assistants)
	}
	policy := q.policy()
	if !Eligible(msg, policy, members) {
		return false
	}
	// Old clients could post this as a quoted control message. It must
	// neither change the local queue nor start a new Codex turn.
	if msg.ReplyTo != "" && strings.TrimSpace(msg.Text) == "@"+policy.Name+" /撤回申请" {
		return false
	}
	priority := classifyOperation(&msg, policy)
	msg.Files = slices.Clone(msg.Files)
	q.mu.Lock()
	if q.ctx.Err() != nil || q.seen[msg.ID] || q.index(msg.ID) >= 0 {
		q.mu.Unlock()
		return false
	}
	if q.cfg.Storage != nil {
		found, err := q.cfg.Storage.Handled(msg.ID)
		if err != nil || found {
			q.mu.Unlock()
			if err != nil {
				q.report("rate", "无法读取任务记录，本次未入队。")
			}
			return false
		}
	}
	q.remember(msg.ID)
	if msg.Role == "human" && !q.cfg.Rate.take(q.cfg.now()) {
		q.mu.Unlock()
		q.report("rate", "已达到每分钟 6 条上限，本次点名已跳过。")
		return false
	}
	pos := len(q.pending)
	if priority {
		pos = 0
	}
	err := q.replace(slices.Insert(slices.Clone(q.pending), pos, entry{msg: msg, delayed: q.busy || q.paused || q.held || len(q.pending) > 0}), q.paused, nil)
	q.mu.Unlock()
	if err != nil {
		q.report("rate", "无法保存点名，本次未入队。")
	}
	return err == nil
}
func (e entry) groupable(self string) bool {
	return e.msg.Operation == "" && e.delayed && e.cohort == "" && e.msg.Role == "human" && len(Mentions(e.msg.Text)) == 1 && requestAlias(e.msg, self) == ""
}

func (q *Queue) ready(e entry) bool {
	return e.msg.Operation != "pending" && !e.inserting && (e.msg.Role == "local" || (!q.offline && e.msg.DiscussionState != "paused" && e.msg.DiscussionState != "ended"))
}
func (q *Queue) head() int {
	if q.ctx.Err() != nil || q.held || q.paused {
		return -1
	}
	return slices.IndexFunc(q.pending, q.ready)
}
func (q *Queue) start() {
	if q.done == nil && q.head() >= 0 {
		q.done = make(chan struct{})
		q.busy = true
		go q.drain()
	}
	if q.cfg.Changed != nil && q.ctx.Err() == nil {
		q.cfg.Changed(len(q.pending), q.paused)
	}
}

// Classify without removing any queue items. A concurrent pause, edit,
// cancellation or change of permissions takes effect before dispatch.
func (q *Queue) take() ([]Message, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.head()
	if i < 0 {
		q.busy = false
		return nil, false
	}
	q.busy = true
	first := q.pending[i]
	batch := []Message{first.msg}
	name := q.policy().Name
	if first.groupable(name) && q.cfg.Group != nil {
		for j := i + 1; j < len(q.pending) && len(batch) < 100; j++ {
			e := q.pending[j]
			if !q.ready(e) || !e.groupable(name) {
				break
			}
			batch = append(batch, e.msg)
		}
		if len(batch) > 1 {
			return batch, true
		}
	}
	q.pending = slices.Delete(q.pending, i, i+1)
	if first.cohort != "" {
		q.pending = slices.DeleteFunc(q.pending, func(e entry) bool {
			if e.cohort != first.cohort || !q.ready(e) {
				return false
			}
			batch = append(batch, e.msg)
			return true
		})
	}
	q.active = batch
	q.start()
	return batch, false
}
func (q *Queue) live(batch []Message) []Message {
	if q.ctx.Err() != nil {
		return nil
	}
	members := q.cfg.Members()
	cfg := q.policy()
	return slices.DeleteFunc(slices.Clone(batch), func(m Message) bool { return !Allowed(m, cfg, members) })
}
func (q *Queue) classify(batch []Message) {
	q.applyGroups(batch, q.group(q.live(batch)))
}

// RestoreGroups accepts only the server-verified result of an existing
// classification. It never creates or restores a removed queue item.
func (q *Queue) RestoreGroups(batch []Message, plan [][]string) {
	q.applyGroups(batch, partition(batch, plan))
}
func (q *Queue) applyGroups(batch []Message, groups [][]Message) {
	q.mu.Lock()
	defer q.mu.Unlock()
	unchanged := true
	previous := -1
	for _, m := range batch {
		i := q.index(m.ID)
		if i < 0 {
			continue
		}
		if i <= previous || !q.pending[i].delayed {
			unchanged = false
		}
		previous = i
		q.pending[i].delayed = false
	}
	if !unchanged {
		return
	}
	for _, g := range groups {
		if len(g) < 2 {
			continue
		}
		for _, m := range g {
			if i := q.index(m.ID); i >= 0 {
				q.pending[i].cohort = g[0].ID
			}
		}
	}
}
func (q *Queue) drain() {
	failed := false
	for {
		batch, group := q.take()
		if len(batch) == 0 {
			if failed {
				q.report("error", "助手处理、附件传输或发帖失败，本次不自动重投。")
			} else {
				q.report("idle", "等待群内点名 @"+q.policy().Name)
			}
			failed = false
			q.mu.Lock()
			if q.head() < 0 {
				close(q.done)
				q.done = nil
				q.mu.Unlock()
				return
			}
			q.mu.Unlock()
			continue
		}
		if group {
			q.classify(batch)
			continue
		}
		err := q.execute(batch)
		q.mu.Lock()
		q.active = nil
		if q.ctx.Err() == nil {
			var state *DiscussionChange
			switch {
			case errors.Is(err, ErrSplit), errors.Is(err, ErrOffline), errors.Is(err, ErrDeferred), errors.As(err, &state):
				var back []entry
				for _, msg := range batch {
					if state != nil && msg.DiscussionID == state.ID {
						if state.State == "ended" {
							continue
						}
						msg.DiscussionState = state.State
					}
					back = append(back, entry{msg: msg})
				}
				q.pending = append(back, q.pending...)
				if errors.Is(err, ErrDeferred) {
					q.paused = true
					failed = true
				}
			case errors.Is(err, ErrHold):
				q.held = true
				failed = true
			case err != nil:
				failed = true
			}
			if err := q.replace(q.pending, q.paused, nil); err != nil {
				failed = true
				q.held = true
			}
		}
		q.mu.Unlock()
	}
}
func singles(batch []Message) [][]Message {
	groups := make([][]Message, len(batch))
	for i := range batch {
		groups[i] = batch[i : i+1 : i+1]
	}
	return groups
}

// The classifier can only select an exact partition. It cannot reorder the
// questions, introduce messages, repeat a wakeup or drop a pending request.
func (q *Queue) group(batch []Message) [][]Message {
	if len(batch) < 2 || q.cfg.Group == nil {
		return singles(batch)
	}
	q.report("busy", "正在判断积压问题的相关性")
	if q.ctx.Err() != nil {
		return nil
	}
	ctx := q.ctx
	plan, err := q.cfg.Group(ctx, slices.Clone(batch))
	if err != nil || ctx.Err() != nil {
		return singles(batch)
	}
	return partition(batch, plan)
}

func partition(batch []Message, plan [][]string) [][]Message {
	membership := map[string]int{}
	for i, ids := range plan {
		if len(ids) == 0 {
			return singles(batch)
		}
		for _, id := range ids {
			if _, seen := membership[id]; seen {
				return singles(batch)
			}
			membership[id] = i
		}
	}
	if len(membership) != len(batch) {
		return singles(batch)
	}
	var groups [][]Message
	order := map[int]int{}
	for _, m := range batch {
		index, ok := membership[m.ID]
		if !ok {
			return singles(batch)
		}
		pos, ok := order[index]
		if !ok {
			pos = len(groups)
			order[index] = pos
			groups = append(groups, nil)
		}
		groups[pos] = append(groups[pos], m)
	}
	return groups
}

func (q *Queue) execute(batch []Message) error {
	live := q.live(batch)
	if len(live) == 0 || q.ctx.Err() != nil {
		return nil
	}
	_, invite := Discussion(live[0], q.policy().Name, live[0].Assistants)
	if live[0].Role == "local" {
		q.report("local", "正在处理本机输入")
	} else {
		q.report("busy", "已收到点名，正在等待助手答复")
	}
	if q.ctx.Err() != nil {
		return q.ctx.Err()
	}
	return q.cfg.Run(q.ctx, live, invite)
}
