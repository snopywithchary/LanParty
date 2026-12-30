package server

import (
	"cmp"
	"context"
	"slices"
	"time"

	"tongpin.local/lan/internal/server/store"
)

type progressKey struct{ id, uid string }
type progressState struct {
	ID      string `json:"id"`
	UID     string `json:"uid"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Since   int64  `json:"since"`
	version string
	seq     int64
}

// Only room-locked code touches the cache. No tool text or task identifiers
// enter the public snapshot. A completed reply is a tombstone for late events.
func (r *room) progressSnapshot() []progressState {
	out := make([]progressState, 0, len(r.progress))
	live := map[string]string{}
	for _, p := range r.people {
		for _, b := range p.bots {
			live[b.card.UID] = b.version
		}
	}
	for _, v := range r.progress {
		if v.State == "done" {
			continue
		}
		if live[v.UID] != v.version && v.State != "failed" && v.State != "cancelled" {
			v.State = "offline"
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b progressState) int {
		if a.ID != b.ID {
			return cmp.Compare(a.ID, b.ID)
		}
		return cmp.Compare(a.UID, b.UID)
	})
	return out
}

func (r *room) putProgress(k progressKey, v progressState) {
	if r.progress == nil {
		r.progress = make(map[progressKey]progressState)
	}
	if _, exists := r.progress[k]; !exists && len(r.progress) >= 256 {
		var first progressKey
		for key, item := range r.progress {
			if first.id == "" || item.Since < r.progress[first].Since {
				first = key
			}
		}
		delete(r.progress, first)
	}
	r.progress[k] = v
}

func (r *room) trackMentions(m store.Message, d params) {
	changed := false
	if d.AsBot && d.ReplyTo != "" {
		for _, id := range append([]string{d.ReplyTo}, d.QuestionIDs...) {
			k := progressKey{id, m.UID()}
			r.putProgress(k, progressState{State: "done", Since: time.Now().UnixMilli()})
			changed = true
		}
	}
	if len(m.Assistants) > 0 {
		for _, p := range r.people {
			for _, b := range p.bots {
				if !b.addressed(m) || b.card.UID == m.UID() || (!b.all && !slices.Contains(b.allowed, m.MemberID) && !(m.Role == "bot" && p.UID == m.MemberID)) {
					continue
				}
				k := progressKey{m.ID, b.card.UID}
				r.putProgress(k, progressState{ID: k.id, UID: k.uid, Name: b.card.Name, State: "waiting", Since: time.Now().UnixMilli(), version: b.version})
				changed = true
			}
		}
	}
	if changed {
		r.changed()
	}
}

func (s *Server) setProgress(ctx context.Context, r *room, p *presence, d params) (any, error) {
	b := p.bots[d.AssistantID]
	if b == nil || b.version != d.Version {
		return nil, store.ErrForbidden
	}
	switch d.State {
	case "queued", "running", "think", "search", "read", "execute", "edit", "fetch", "approval", "posting", "failed", "cancelled", "offline":
	default:
		return nil, store.ErrInvalid
	}
	if d.Sequence <= 0 || d.ID == "" {
		return nil, store.ErrInvalid
	}
	k := progressKey{d.ID, b.card.UID}
	old := r.progress[k]
	if old.State == "done" || old.seq >= d.Sequence {
		return true, nil
	}
	if _, err := s.question(ctx, r, p, b, d.ID); err != nil {
		return nil, err
	}
	next := progressState{ID: d.ID, UID: b.card.UID, Name: b.card.Name, State: d.State, Since: time.Now().UnixMilli(), version: b.version, seq: d.Sequence}
	if old.State == next.State && old.version == next.version {
		next.Since = old.Since
	}
	r.putProgress(k, next)
	if old.Since != next.Since || old.State != next.State {
		r.changed()
	}
	return true, nil
}
