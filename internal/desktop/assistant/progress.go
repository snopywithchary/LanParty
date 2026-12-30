package assistant

import (
	"context"
	"errors"
	"sync"
	"time"

	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/wake"
)

type reportState struct {
	mu      sync.Mutex
	seq     int64
	pending map[string]string
	active  []string
	state   string
	sending bool
}

// Coalesce bursts without blocking the agent, its RPC reader or the queue.
func (r *run) progressLocked(id, state string) {
	p := &r.progress
	if id == "" || r.online.Load() == nil {
		return
	}
	if p.pending == nil {
		p.pending = map[string]string{}
	}
	p.pending[id] = state
	if !p.sending {
		p.sending = true
		go r.flushProgress()
	}
}
func (r *run) flushProgress() {
	p := &r.progress
	for {
		p.mu.Lock()
		if len(p.pending) == 0 || r.ctx.Err() != nil {
			p.sending = false
			p.mu.Unlock()
			return
		}
		var id, state string
		for id, state = range p.pending {
			break
		}
		delete(p.pending, id)
		p.seq = max(p.seq+1, time.Now().UnixMilli())
		seq := p.seq
		p.mu.Unlock()
		ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
		_, _ = r.call(ctx, "bot.progress", encode(map[string]any{"id": id, "state": state, "sequence": seq}))
		cancel()
	}
}
func (r *run) queuedProgress(id, state string) {
	p := &r.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, active := range p.active {
		if active == id {
			return
		}
	}
	r.progressLocked(id, state)
}
func (r *run) queueProgress(m wake.Message) {
	if m.Role == "local" {
		return
	}
	state := "queued"
	if r.queue.AwaitingApproval(m.ID) {
		state = "approval"
	}
	r.queuedProgress(m.ID, state)
}
func (r *run) includeProgress(m wake.Message) {
	if m.Role == "local" {
		return
	}
	p := &r.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	p.active = append(p.active, m.ID)
	if p.state == "" {
		p.state = "running"
	}
	r.progressLocked(m.ID, p.state)
}
func (r *run) showProgress(state string) {
	p := &r.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.active) == 0 {
		return
	}
	if state != "" && p.state == state {
		return
	}
	if state != "" {
		p.state = state
	}
	for _, id := range p.active {
		r.progressLocked(id, p.state)
	}
}
func (r *run) finishProgress(err error) {
	p := &r.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range p.active {
		delete(p.pending, id)
		if err != nil {
			state := "failed"
			switch {
			case errors.Is(err, codex.ErrInterrupted), errors.Is(err, context.Canceled):
				state = "cancelled"
			case errors.Is(err, wake.ErrOffline), errors.Is(err, offline), errors.Is(err, codex.ErrDisconnected), errors.Is(err, codex.ErrTimeout):
				state = "offline"
			case errors.Is(err, wake.ErrDeferred):
				state = "queued"
			}
			r.progressLocked(id, state)
		}
	}
	p.active = nil
	p.state = ""
}
