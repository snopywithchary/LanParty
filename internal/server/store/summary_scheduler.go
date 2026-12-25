package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sync"
	"time"

	"gorm.io/gorm"
)

const (
	summaryBatch   = 100
	summaryBudget  = 16000
	summaryIdle    = 10 * time.Minute
	summaryAck     = 10 * time.Second
	summaryLease   = 45 * time.Second
	summaryTimeout = 5 * time.Minute
)

type summaryPresence struct {
	uid string
	at  time.Time
}

type summaryWorker struct {
	rooms map[string]summaryPresence
	loads []time.Time
	cool  time.Time
	busy  bool
}

type reservation struct {
	device, uid, id, lease string
	base, start            int64
	until, deadline        time.Time
	claimed                bool
}

// For a short, unchanged tail the next possible trigger is the idle deadline.
type summaryWait struct {
	through, latest int64
	due             time.Time
}

// One scheduler per server. The lock reserves a group and a device together.
// Neither heartbeats nor active leases are restored from the database.
type Scheduler struct {
	mu      sync.Mutex
	s       *Store
	now     func() time.Time
	workers map[string]*summaryWorker
	active  map[string]*reservation
	waiting map[string]summaryWait
}

func NewScheduler(s *Store) *Scheduler {
	return &Scheduler{
		s: s, now: time.Now,
		workers: make(map[string]*summaryWorker),
		active:  make(map[string]*reservation),
		waiting: make(map[string]summaryWait),
	}
}

func (q *Scheduler) release(group string) {
	if r := q.active[group]; r != nil {
		q.workers[r.device].busy = false
		delete(q.active, group)
	}
}

func (q *Scheduler) Disconnect(group, uid string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, w := range q.workers {
		if w.rooms[group].uid == uid {
			delete(w.rooms, group)
		}
	}
	if r := q.active[group]; r != nil && r.uid == uid {
		q.release(group)
	}
}

// Device reservations may outlive a heartbeat while a job is being renewed.
// Retain the load history only for its scheduling window.
func (q *Scheduler) Expire(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for id, w := range q.workers {
		for group, p := range w.rooms {
			if !p.at.After(now.Add(-summaryLease)) {
				delete(w.rooms, group)
			}
		}
		if !w.busy && len(w.rooms) == 0 && (len(w.loads) == 0 || !w.loads[len(w.loads)-1].After(now.Add(-24*time.Hour))) {
			delete(q.workers, id)
		}
	}
}

func (q *Scheduler) assign(group string, state summaryState, now time.Time) {
	var device string
	var best *summaryWorker
	for id, w := range q.workers {
		if w.busy || now.Before(w.cool) || !w.rooms[group].at.After(now.Add(-summaryLease)) {
			continue
		}
		// Favor the least used device over the last day, then the longest idle.
		w.loads = slices.DeleteFunc(w.loads, func(at time.Time) bool { return !at.After(now.Add(-24 * time.Hour)) })
		n := len(w.loads)
		if best == nil || n < len(best.loads) || (n == len(best.loads) && n > 0 && w.loads[n-1].Before(best.loads[n-1])) {
			best, device = w, id
		}
	}
	if best == nil {
		return
	}
	best.busy = true
	best.loads = append(best.loads, now)
	q.active[group] = &reservation{device: device, uid: best.rooms[group].uid, id: state.Job.ID, lease: rand.Text(),
		base: state.Version, start: state.Through, until: now.Add(summaryAck), deadline: now.Add(summaryTimeout)}
}

func (s *Store) summaryRange(tx *gorm.DB, group string, start, end int64) ([]Message, error) {
	if start < 0 || end <= start {
		return nil, ErrInvalid
	}
	var rows []messageRow
	err := tx.Where("group_id = ? AND seq > ? AND seq <= ?", group, start, end).Order("seq").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	if int64(len(rows)) != end-start {
		return nil, ErrMissing
	}
	return s.decodeRows(tx, rows)
}

func (q *Scheduler) fail(tx *gorm.DB, group string, state summaryState, note string, now time.Time) error {
	state.Job.Failures++
	state.Job.Error = note
	if err := q.s.saveSummary(tx, group, state); err != nil {
		return err
	}
	q.workers[q.active[group].device].cool = now.Add(30 * time.Second)
	q.release(group)
	return nil
}

func (q *Scheduler) plan(db *gorm.DB, group string, force bool) error {
	now := q.now()
	r := q.active[group]
	if r != nil && now.Before(r.until) {
		return nil
	}
	state, err := q.s.readSummary(db, group)
	if err != nil {
		return err
	}
	if state.Paused {
		return nil
	}
	if r != nil {
		if state.Job == nil || state.Job.ID != r.id {
			q.release(group)
		} else if err = q.fail(db, group, state, "租约或执行超时", now); err != nil {
			return err
		}
	}
	if state.Job == nil {
		latest, err := latestSeq(db, group)
		if err != nil || latest == state.Through {
			return err
		}
		wait := q.waiting[group]
		if !force && !state.Catchup && wait.through == state.Through &&
			wait.latest == latest && (wait.due.IsZero() || now.Before(wait.due)) {
			return nil
		}
		messages, err := q.s.summaryRange(db, group, state.Through, min(latest, state.Through+summaryBatch))
		if err != nil {
			return err
		}
		units := 0
		var end int64
		for _, m := range messages {
			units += (summaryLength(m.Text)+1)/2 + 8
			end = m.Seq
			if units >= summaryBudget {
				break
			}
		}
		if !force && !state.Catchup && len(messages) < summaryBatch && units < summaryBudget {
			wait := summaryWait{through: state.Through, latest: latest}
			if len(messages) >= 10 {
				wait.due = time.UnixMilli(messages[len(messages)-1].TS).Add(summaryIdle)
			}
			if wait.due.IsZero() || now.Before(wait.due) {
				q.waiting[group] = wait
				return nil
			}
		}
		delete(q.waiting, group)
		state.Job = &summaryJob{ID: rand.Text(), End: end}
		state.Catchup = end < latest
		if err = q.s.saveSummary(db, group, state); err != nil {
			return err
		}
	}
	if state.Job.Failures < 3 {
		q.assign(group, state, now)
	}
	return nil
}

func (q *Scheduler) Tick(ctx context.Context, group string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.plan(q.s.db.WithContext(ctx), group, false)
}

// SetPaused is restricted to server administration. A paused job keeps its
// frozen range, but an execution interrupted by the pause loses its lease.
func (q *Scheduler) SetPaused(ctx context.Context, group string, paused bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	db := q.s.db.WithContext(ctx)
	state, err := q.s.readSummary(db, group)
	if err != nil || state.Paused == paused {
		return err
	}
	state.Paused = paused
	if err = q.s.saveSummary(db, group, state); err != nil {
		return err
	}
	q.release(group)
	return nil
}

// Retry is a server administration operation, never a member RPC.
func (q *Scheduler) Retry(ctx context.Context, group string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	db := q.s.db.WithContext(ctx)
	state, err := q.s.readSummary(db, group)
	if err != nil {
		return err
	}
	if state.Job == nil || state.Job.Failures < 3 {
		return ErrConflict
	}
	state.Job.Failures, state.Job.Error = 0, ""
	return q.s.saveSummary(db, group, state)
}

type summaryRequest struct {
	Device    string          `json:"device"`
	Available *bool           `json:"available"`
	ID        string          `json:"id"`
	Lease     string          `json:"lease"`
	Offset    int             `json:"offset"`
	Result    json.RawMessage `json:"result"`
}

var summaryDeviceID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func (q *Scheduler) heartbeat(db *gorm.DB, group, uid string, d summaryRequest) (any, error) {
	if !summaryDeviceID.MatchString(d.Device) || d.Available == nil {
		return nil, ErrInvalid
	}
	w := q.workers[d.Device]
	if w == nil {
		w = &summaryWorker{rooms: make(map[string]summaryPresence)}
		q.workers[d.Device] = w
	}
	now := q.now()
	p := w.rooms[group]
	if p.uid != "" && p.uid != uid && p.at.After(now.Add(-summaryLease)) {
		return nil, ErrForbidden
	}
	// A renewed job may outlive the previous heartbeat. Its device still
	// belongs to the authenticated holder until the lease is released.
	if r := q.active[group]; r != nil && r.device == d.Device && r.uid != uid && now.Before(r.until) {
		return nil, ErrForbidden
	}
	if *d.Available {
		w.rooms[group] = summaryPresence{uid, now}
	} else {
		delete(w.rooms, group)
		if r := q.active[group]; r != nil && r.device == d.Device && r.uid == uid {
			q.release(group)
		}
	}
	if err := q.plan(db, group, false); err != nil {
		return nil, err
	}
	if r := q.active[group]; r != nil && r.device == d.Device && r.uid == uid && !r.claimed {
		return map[string]string{"offer": r.id, "lease": r.lease}, nil
	}
	return struct{}{}, nil
}

func (q *Scheduler) Call(ctx context.Context, group, uid, action string, data json.RawMessage) (any, error) {
	var d summaryRequest
	if group == "" || uid == "" || (len(data) > 0 && json.Unmarshal(data, &d) != nil) || d.Offset < 0 {
		return nil, ErrInvalid
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	db := q.s.db.WithContext(ctx)
	switch action {
	case "summary.get", "summary.request":
		if action == "summary.request" {
			if err := q.plan(db, group, true); err != nil {
				return nil, err
			}
		}
		return q.status(db, group, d.Offset, action == "summary.get")
	case "worker.heartbeat":
		return q.heartbeat(db, group, uid, d)
	case "job.complete":
		return q.complete(db, group, uid, d)
	case "job.claim", "job.renew", "job.fail":
		state, r, err := q.check(db, group, uid, d)
		if err != nil {
			return nil, err
		}
		if action == "job.fail" {
			if !r.claimed {
				return nil, ErrConflict
			}
			return true, q.fail(db, group, state, "执行端报告失败", q.now())
		}
		if (action == "job.claim") == r.claimed {
			return nil, ErrConflict
		}
		var result any = true
		if action == "job.claim" {
			messages, base, err := q.batch(db, group, state)
			if err != nil {
				return nil, err
			}
			result = summaryPayload(r, messages, base)
		}
		now := q.now()
		if !now.Before(r.until) {
			return nil, ErrConflict
		}
		r.claimed = true
		r.until = now.Add(summaryLease)
		if r.deadline.Before(r.until) {
			r.until = r.deadline
		}
		return result, nil
	default:
		return nil, ErrInvalid
	}
}

func (q *Scheduler) check(db *gorm.DB, group, uid string, d summaryRequest) (summaryState, *reservation, error) {
	r := q.active[group]
	if r == nil || r.uid != uid || r.id != d.ID || r.lease != d.Lease || r.device != d.Device {
		return summaryState{}, nil, ErrConflict
	}
	state, err := q.s.readSummary(db, group)
	if err != nil {
		return state, nil, err
	}
	if state.Paused || state.Job == nil || state.Job.ID != r.id || r.start != state.Through || r.base != state.Version || !q.now().Before(r.until) {
		return state, nil, ErrConflict
	}
	return state, r, nil
}

func (q *Scheduler) batch(db *gorm.DB, group string, state summaryState) ([]Message, json.RawMessage, error) {
	messages, err := q.s.summaryRange(db, group, state.Through, state.Job.End)
	if err != nil {
		return nil, nil, err
	}
	last, err := q.s.currentRevision(db, group, state.Version)
	return messages, last.CurrentSummary, err
}

func summaryPayload(r *reservation, messages []Message, previous json.RawMessage) any {
	rows := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		row := map[string]any{"id": m.ID, "text": m.Text, "ts": m.TS, "from": m.From, "replyTo": m.ReplyTo}
		if len(m.Files) > 0 {
			files := make([]map[string]string, 0, len(m.Files))
			for _, f := range m.Files {
				files = append(files, map[string]string{"id": f.ID, "name": f.Name})
			}
			row["files"] = files
		}
		rows = append(rows, row)
	}
	out := map[string]any{"id": r.id, "lease": r.lease, "messages": rows}
	if previous != nil {
		out["previous"] = previous
	}
	return out
}

func (q *Scheduler) complete(db *gorm.DB, group, uid string, d summaryRequest) (any, error) {
	var version int64
	err := db.Transaction(func(tx *gorm.DB) error {
		var row summaryRevisionRow
		err := tx.Where("group_id = ? AND job_id = ?", group, d.ID).Take(&row).Error
		if err == nil {
			old, err := q.s.revision(row)
			if err != nil {
				return err
			}
			if old.UID != uid || old.Lease != d.Lease || old.Device != d.Device {
				return ErrConflict
			}
			version = row.Version
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		state, r, err := q.check(tx, group, uid, d)
		if err != nil {
			return err
		}
		if !r.claimed {
			return ErrConflict
		}
		messages, base, err := q.batch(tx, group, state)
		if err != nil {
			return err
		}
		result, err := validateSummary(d.Result, messages, base)
		if err != nil {
			return err
		}
		now := q.now()
		if !now.Before(r.until) {
			return ErrConflict
		}
		version = state.Version + 1
		rev := summaryRevision{summaryResult: result, ID: r.id, Version: version, At: now.UnixMilli(), Start: state.Through, End: state.Job.End}
		return q.s.recordSummary(tx, group, state, summaryReceipt{Revision: rev, UID: uid, Lease: r.lease, Device: r.device})
	})
	if err != nil {
		return nil, err
	}
	if r := q.active[group]; r != nil && r.id == d.ID {
		q.release(group)
	}
	return map[string]int64{"version": version}, nil
}

func (q *Scheduler) status(db *gorm.DB, group string, offset int, history bool) (any, error) {
	state, err := q.s.readSummary(db, group)
	if err != nil {
		return nil, err
	}
	latest, err := latestSeq(db, group)
	if err != nil {
		return nil, err
	}
	n := latest - state.Through
	devices := 0
	cutoff := q.now().Add(-summaryLease)
	for _, w := range q.workers {
		if w.rooms[group].at.After(cutoff) {
			devices++
		}
	}
	out := map[string]any{"through": state.Through, "version": state.Version, "pending": n, "batches": (n + summaryBatch - 1) / summaryBatch,
		"paused": state.Paused, "devices": devices, "job": nil}
	if j := state.Job; j != nil {
		label := "排队中"
		if j.Failures >= 3 {
			label = "待处理"
		} else if r := q.active[group]; r != nil {
			label = "已预留"
			if r.claimed {
				label = "整理中"
			}
		}
		out["job"] = map[string]any{"state": label, "error": j.Error, "failures": j.Failures, "end": j.End}
	}
	if state.Version > 0 {
		last, err := q.s.currentRevision(db, group, state.Version)
		if err != nil {
			return nil, err
		}
		out["last"] = last.At
		if history {
			out["current"] = last
		}
	}
	if history {
		var rows []summaryRevisionRow
		if err = db.Where("group_id = ?", group).Order("version DESC").Offset(offset).Limit(10).Find(&rows).Error; err != nil {
			return nil, err
		}
		revisions := make([]summaryRevision, 0, len(rows))
		for _, row := range rows {
			receipt, err := q.s.revision(row)
			if err != nil {
				return nil, err
			}
			revisions = append(revisions, receipt.Revision)
		}
		out["revisions"] = revisions
	}
	return out, nil
}
