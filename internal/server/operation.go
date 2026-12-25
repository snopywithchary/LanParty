package server

import (
	"context"
	"strings"
	"tongpin.local/lan/internal/server/store"
)

// A volatile receipt for the requester. It is never an authorization source.
// Called under the room lock. Only the addressed binding may report a state.
func (s *Server) operationStatus(ctx context.Context, r *room, p *presence, d params) (any, error) {
	if d.ID == "" {
		return nil, store.ErrInvalid
	}
	if !d.AsBot {
		msg, err := s.db.FindMessage(ctx, r.group.ID, d.ID)
		if err != nil {
			return nil, err
		}
		if msg.Role != "human" || msg.MemberID != p.UID || d.Text != "" {
			return nil, store.ErrForbidden
		}
		return r.operations[d.ID], nil
	}
	b := p.bots[d.AssistantID]
	msg, err := s.question(ctx, r, p, b, d.ID)
	if err != nil {
		return nil, err
	}
	words := strings.Fields(msg.Text)
	if len(words) < 3 || words[1] != "/执行" {
		return nil, store.ErrInvalid
	}
	rank := map[string]int{"pending": 1, "approved": 2, "running": 3, "closed": 4, "done": 4, "unknown": 4}
	if rank[d.Text] == 0 {
		return nil, store.ErrInvalid
	}
	if r.operations == nil {
		r.operations = make(map[string]string)
	}
	prev := r.operations[d.ID]
	if prev == "" {
		if len(r.operationIDs) >= 1024 {
			delete(r.operations, r.operationIDs[0])
			r.operationIDs = r.operationIDs[1:]
		}
		r.operationIDs = append(r.operationIDs, d.ID)
	}
	if rank[d.Text] > rank[prev] {
		r.operations[d.ID] = d.Text
	}
	return true, nil
}
