package server

import (
	"context"
	"encoding/json"
	"errors"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/archive"
	"tongpin.local/lan/internal/server/store"
)

var errLease = errors.New("stale summary lease")
var errReview = errors.New("stale knowledge version")

func (s *Server) readArchive(ctx context.Context, req *protocol.Request) (any, error) {
	group := req.RoomID
	switch req.Action {
	case "fileGet":
		return s.files.Call(ctx, group, req.MemberID, req.Action, req.Data)
	case "history.facets":
		return s.index.Facets(ctx, group, req.Data)
	case "history.search":
		hits, err := s.index.Search(ctx, group, req.Data)
		if err != nil {
			return nil, err
		}
		type result struct {
			message
			Matches []archive.Match `json:"matches"`
		}
		page := make([]result, 0, len(hits))
		for _, h := range hits {
			page = append(page, result{public(h.Message), h.Matches})
		}
		return page, nil
	case "history.progress":
		n, total := s.index.Progress(group)
		return map[string]int64{"indexed": n, "total": total}, nil
	case "history.locate":
		rows, err := s.index.Locate(ctx, group, req.Data)
		if err != nil {
			return nil, err
		}
		out := make([]message, 0, len(rows))
		for _, m := range rows {
			out = append(out, public(m))
		}
		return out, nil
	case "context.get":
		var d struct{ ID string }
		if json.Unmarshal(req.Data, &d) != nil || d.ID == "" {
			return nil, store.ErrInvalid
		}
		return archive.Context(ctx, s.db, group, d.ID)
	case "knowledge.search":
		return s.db.SearchKnowledge(ctx, group, req.MemberID, req.Data)
	default:
		return nil, store.ErrInvalid
	}
}

// Called with the room lock held. Membership changes, accepted answers and
// reviews have a deterministic order relative to each question's sequence.
func (s *Server) updateArchive(ctx context.Context, r *room, p *presence, req *protocol.Request) (any, error) {
	group := r.group.ID
	switch req.Action {
	case "knowledge.review":
		var d struct {
			Action, UID string
			Enabled     bool
		}
		if json.Unmarshal(req.Data, &d) != nil {
			return nil, store.ErrInvalid
		}
		if d.Action == "maintain" && d.Enabled && r.people[d.UID] == nil {
			return nil, store.ErrMissing
		}
		value, err := s.db.ReviewKnowledge(ctx, group, p.UID, p.Name, req.Data)
		if errors.Is(err, store.ErrConflict) {
			return nil, errReview
		}
		return value, err
	case "summary.get", "summary.request", "worker.heartbeat", "job.claim", "job.renew", "job.complete", "job.fail":
		// Detached memberships remain visible briefly. A late heartbeat
		// must not revive their scheduling slot.
		if req.Action == "worker.heartbeat" && p.stream == nil {
			return nil, errOffline
		}
		value, err := s.scheduler.Call(ctx, group, p.UID, req.Action, req.Data)
		if errors.Is(err, store.ErrConflict) {
			return nil, errLease
		}
		return value, err
	default:
		return nil, store.ErrInvalid
	}
}
