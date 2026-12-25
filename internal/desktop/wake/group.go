package wake

import "slices"

// GroupSnapshot omits private drafts and roster data. Read the current input
// and pending list under one lock so a handoff never appears in both.
func (q *Queue) GroupSnapshot() (active, pending []Message, paused bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	public := func(list []Message, m Message) []Message {
		if m.Role == "local" {
			return list
		}
		m.Assistants = nil
		return append(list, m)
	}
	for _, m := range q.active {
		active = public(active, m)
	}
	for _, e := range q.pending {
		if !e.inserting {
			pending = public(pending, e.msg)
		}
	}
	return active, pending, q.paused
}

// MoveGroup moves between the visible group rows only. An anchor invalidated by
// the other window (or dispatch) cannot silently refer to a different row.
func (q *Queue) MoveGroup(id, anchor string, position int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	var slots []int
	from := -1
	for i, e := range q.pending {
		if e.msg.Role == "local" || e.inserting || e.msg.Operation == "pending" {
			continue
		}
		if e.msg.ID == id {
			from = len(slots)
		}
		slots = append(slots, i)
	}
	if from < 0 || position < 0 || position >= len(slots) || q.pending[slots[position]].msg.ID != anchor {
		return errGone
	}
	if from == position {
		return nil
	}
	next := slices.Clone(q.pending)
	step := 1
	if position < from {
		step = -1
	}
	for i := from; i != position; i += step {
		next[slots[i]] = q.pending[slots[i+step]]
	}
	next[slots[position]] = q.pending[slots[from]]
	for _, i := range slots {
		next[i].cohort = ""
		next[i].delayed = false
	}
	return q.replace(next, q.paused, nil)
}

// Pending approvals cannot be confused with actionable queue entries. A late
// reject must not cancel a task already approved in the other window.
func (q *Queue) RemoveGroup(id string, reject bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.index(id)
	if i < 0 || q.pending[i].inserting || q.pending[i].msg.Role == "local" {
		return errGone
	}
	m := q.pending[i].msg
	if (m.Operation == "pending") != reject {
		return errGone
	}
	return q.replace(slices.Delete(slices.Clone(q.pending), i, i+1), q.paused, nil)
}
