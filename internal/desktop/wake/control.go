package wake

import (
	"errors"
	"slices"
	"strings"
)

var errGone = errors.New("该项已投递或已取消。")

type DiscussionChange struct{ ID, State string }

func (d *DiscussionChange) Error() string { return "讨论已暂停或结束。" }

func (q *Queue) index(id string) int {
	return slices.IndexFunc(q.pending, func(e entry) bool { return e.msg.ID == id })
}
func entries(next []entry) []Message {
	ms := make([]Message, 0, len(next))
	for _, e := range next {
		ms = append(ms, e.msg)
	}
	return ms
}
func (q *Queue) AwaitingApproval(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.index(id)
	return i >= 0 && q.pending[i].msg.Operation == "pending"
}

func (q *Queue) Snapshot() ([]Message, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return entries(q.pending), q.paused
}
func (q *Queue) replace(next []entry, paused bool, files []Blob) error {
	if q.ctx.Err() != nil {
		return q.ctx.Err()
	}
	if q.cfg.Storage != nil {
		ms := append(slices.Clone(q.active), entries(next)...)
		if err := q.cfg.Storage.SaveQueue(ms, paused, files); err != nil {
			return errors.New("队列保存失败，请检查本机存储。")
		}
	}
	q.pending = next
	q.paused = paused
	q.start()
	return nil
}
func (q *Queue) Local(m Message, files []Blob) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if m.ID == "" || m.Role != "local" || q.seen[m.ID] || strings.TrimSpace(m.Text) == "" && len(m.Files) == 0 {
		return errors.New("本机输入无效。")
	}
	if err := q.replace(append(slices.Clone(q.pending), entry{msg: m}), q.paused, files); err != nil {
		return err
	}
	q.remember(m.ID)
	return nil
}
func (q *Queue) Connected(online bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.offline = !online
	q.start()
}
func (q *Queue) Hold(value bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.held = value
	q.start()
}
func (q *Queue) Pause(value bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.replace(q.pending, value, nil)
}
func (q *Queue) Move(id string, to int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.index(id)
	if i < 0 || to < 0 || to >= len(q.pending) || q.pending[i].inserting {
		return errGone
	}
	next := slices.Delete(slices.Clone(q.pending), i, i+1)
	next = slices.Insert(next, to, q.pending[i])
	for j := range next {
		next[j].cohort = ""
		next[j].delayed = false
	}
	return q.replace(next, q.paused, nil)
}
func (q *Queue) Edit(id, text string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.index(id)
	if i < 0 || q.pending[i].inserting {
		return errGone
	}
	if q.pending[i].msg.Role != "local" || strings.TrimSpace(text) == "" {
		return errors.New("只能编辑本人未投递的输入。")
	}
	next := slices.Clone(q.pending)
	next[i].msg.Text = text
	return q.replace(next, q.paused, nil)
}
func (q *Queue) Remove(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if id == "" {
		return q.replace(slices.DeleteFunc(slices.Clone(q.pending), func(e entry) bool { return !e.inserting }), q.paused, nil)
	}
	i := q.index(id)
	if i < 0 || q.pending[i].inserting {
		return errGone
	}
	return q.replace(slices.Delete(slices.Clone(q.pending), i, i+1), q.paused, nil)
}

// Reserve a queue item for steer. Only the durable submission checkpoint
// removes it from the queue. A pre-dispatch refusal releases the reservation.
func (q *Queue) Claim(id string) (Message, func(bool) error, error) {
	return q.claim(id, false)
}
func (q *Queue) ClaimGroup(id string) (Message, func(bool) error, error) {
	return q.claim(id, true)
}
func (q *Queue) claim(id string, group bool) (Message, func(bool) error, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.index(id)
	if i < 0 || !q.ready(q.pending[i]) || (q.pending[i].msg.Operation != "" && q.pending[i].msg.Operation != "owner") || group && q.pending[i].msg.Role == "local" {
		return Message{}, nil, errGone
	}
	q.pending[i].inserting = true
	q.start()
	return q.pending[i].msg, func(sent bool) error {
		// A cancelled reservation must observe any revocation that arrived while
		// its attachments were being prepared. Read the roster outside the queue lock.
		var members []Member
		if !sent && q.cfg.Members != nil {
			members = q.cfg.Members()
		}
		q.mu.Lock()
		defer q.mu.Unlock()
		i := q.index(id)
		if i < 0 {
			return nil
		}
		m := q.pending[i].msg
		if sent || m.DiscussionState == "ended" || !Allowed(m, q.policy(), members) {
			return q.replace(slices.Delete(slices.Clone(q.pending), i, i+1), q.paused, nil)
		}
		q.pending[i].inserting = false
		q.start()
		return nil
	}, nil
}
func (q *Queue) Discussion(id, state string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if id == "" || state != "active" && state != "paused" && state != "ended" {
		return errors.New("无效的讨论状态。")
	}
	next := slices.Clone(q.pending)
	changed := false
	for i, e := range next {
		if e.msg.DiscussionID == id && e.msg.DiscussionState != state {
			next[i].msg.DiscussionState = state
			changed = true
		}
	}
	if !changed {
		return nil
	}
	next = slices.DeleteFunc(next, func(e entry) bool { return e.msg.DiscussionState == "ended" && !e.inserting })
	return q.replace(next, q.paused, nil)
}

func (q *Queue) Recheck() error {
	members := q.cfg.Members()
	q.mu.Lock()
	defer q.mu.Unlock()
	policy := q.policy()
	next := slices.DeleteFunc(slices.Clone(q.pending), func(e entry) bool { return !e.inserting && !Allowed(e.msg, policy, members) })
	return q.replace(next, q.paused, nil)
}
