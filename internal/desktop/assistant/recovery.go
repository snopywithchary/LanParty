package assistant

import (
	"errors"
	"slices"
	"strings"
	"time"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/wake"
)

type results interface {
	Failed(id, reason string) error
	Failures() ([]string, error)
	ClearFailures() error
}

// Only an explicit refusal can undo an input checkpoint. Keep the in-memory
// record until the original inputs and queue pause are committed together.
func (r *run) rejected(job binding.Pending) error {
	r.journal.Lock()
	defer r.journal.Unlock()
	storage, ok := r.c.store.(interface {
		Rejected(profile.Account, binding.Pending) error
	})
	if !ok || job.TurnID != "" || job.Attempted || job.ClientID == "" {
		return checkReceipt
	}
	i := slices.IndexFunc(r.pending, func(p binding.Pending) bool { return p.RequestID == job.RequestID && p.ClientID == job.ClientID })
	if i < 0 || storage.Rejected(r.c.account, job) != nil {
		return saveFailed
	}
	r.pending = slices.Delete(r.pending, i, i+1)
	r.c.update(func(s *Status) { s.Pending = len(r.pending) })
	return nil
}
func (r *run) recordFailure(batch []wake.Message, err error) {
	var state *wake.DiscussionChange
	if err == nil || r.ctx.Err() != nil || len(batch) == 0 || errors.Is(err, wake.ErrOffline) || errors.Is(err, wake.ErrSplit) || errors.Is(err, wake.ErrDeferred) || errors.Is(err, wake.ErrHold) || errors.As(err, &state) {
		return
	}
	if storage, ok := r.c.store.(results); ok {
		reason := strings.TrimSpace(err.Error())
		if errors.Is(err, codex.ErrAccount) {
			reason = codex.ErrAccount.Error()
		}
		if storage.Failed(batch[0].ID, time.Now().Format("2006-01-02 15:04")+" · "+reason) != nil {
			r.eventError(saveFailed)
		}
	}
}
