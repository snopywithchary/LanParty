package server

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"tongpin.local/lan/internal/protocol"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"
	"tongpin.local/lan/internal/server/store"
)

// Bindings are live capabilities. Only card is included in public member lists.
type binding struct {
	card    member
	version string
	all     bool
	allowed []string
}

var (
	errBinding     = fmt.Errorf("assistant binding: %w", store.ErrConflict)
	versionPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	profileControl = regexp.MustCompile("[\x00-\x1f\x7f\u202a-\u202e\u2066-\u2069]")
)

func (r *room) dropBot(p *presence) {
	if len(p.bots) > 0 {
		p.bots = nil
		r.changed()
	}
}

func (r *room) configureBot(p *presence, action string, d params) (any, error) {
	b := p.bots[d.AssistantID]
	if !protocol.ValidAssistant(d.AssistantID) || !versionPattern.MatchString(d.Version) {
		return nil, store.ErrInvalid
	}
	if action == "bot.busy" {
		if b == nil || b.version != d.Version {
			return nil, store.ErrForbidden
		}
		if b.card.Busy != d.Busy {
			b.card.Busy = d.Busy
			r.changed()
		}
		return true, nil
	}
	ack := map[string]string{"cursor": cursor(r.seq)}
	if d.Name == "" {
		if b != nil && b.version != d.Version {
			return nil, store.ErrForbidden
		}
		if b != nil {
			delete(p.bots, d.AssistantID)
			r.changed()
		}
		return ack, nil
	}
	name := store.NormalizeName(d.Name)
	project := norm.NFC.String(strings.TrimSpace(d.Project))
	responsibility := norm.NFC.String(strings.TrimSpace(d.Responsibility))
	if !store.ValidName(name) || len(utf16.Encode([]rune(project))) > 32 || len(utf16.Encode([]rune(responsibility))) > 512 ||
		profileControl.MatchString(project) || profileControl.MatchString(responsibility) ||
		(!d.AllMembers && len(d.Allowed) == 0) || slices.Contains(d.Allowed, "") {
		return nil, store.ErrInvalid
	}
	id := protocol.AssistantUID(p.UID, d.AssistantID)
	for _, m := range r.roster() {
		if m.UID != id && strings.EqualFold(m.Name, name) {
			return nil, errTaken
		}
	}
	card := member{Role: "bot", UID: id, By: p.Name, Name: name, Project: project, Responsibility: responsibility}
	if b != nil && b.version == d.Version {
		card.Busy = b.card.Busy
		if b.card == card && b.all == d.AllMembers && slices.Equal(b.allowed, d.Allowed) {
			return ack, nil
		}
		if !d.Update {
			return nil, errBinding
		}
	} else if d.Update {
		return nil, store.ErrForbidden
	}
	if p.bots == nil {
		p.bots = make(map[string]*binding)
	}
	p.bots[d.AssistantID] = &binding{card: card, version: d.Version, all: d.AllMembers, allowed: d.Allowed}
	r.changed()
	return ack, nil
}

func (r *room) snapshotBots(in *store.Input) {
	cards := make([]member, 0)
	versions := make(map[string]string)
	for _, p := range r.people {
		for _, b := range p.bots {
			cards = append(cards, b.card)
			versions[b.card.UID] = b.version
		}
	}
	slices.SortFunc(cards, func(a, b member) int { return strings.Compare(a.UID, b.UID) })
	in.Assistants, _ = json.Marshal(cards)
	in.AssistantVersions = versions
}

func mentioned(text, name string) bool {
	return slices.Contains(protocol.Mentions(text), name)
}

// Even after an offline re-registration a reused version cannot transfer
// an earlier mention from one display name to another.
func (b *binding) presentAt(msg store.Message) bool {
	if msg.AssistantVersions[b.card.UID] != b.version {
		return false
	}
	var cards []member
	return json.Unmarshal(msg.Assistants, &cards) == nil && slices.ContainsFunc(cards, func(m member) bool {
		return m.Role == "bot" && m.UID == b.card.UID && m.Name == b.card.Name
	})
}

// A live rename keeps the same assistant and binding version. Authorize
// the name on the original card, never a replacement with that name.
func (b *binding) addressed(msg store.Message) bool {
	if msg.AssistantVersions[b.card.UID] != b.version {
		return false
	}
	var cards []member
	return json.Unmarshal(msg.Assistants, &cards) == nil && slices.ContainsFunc(cards, func(m member) bool {
		return m.Role == "bot" && m.UID == b.card.UID && mentioned(msg.Text, m.Name)
	})
}

// Use the authenticated sender in the stored message, never an identity or
// display name supplied by a worker. The asker need not still be connected.
func (s *Server) question(ctx context.Context, r *room, p *presence, b *binding, id string) (store.Message, error) {
	msg, err := s.db.FindMessage(ctx, r.group.ID, id)
	if err != nil {
		return store.Message{}, err
	}
	// Admission checks age once. Queued tasks and approvals have no deadline.
	if (msg.Role != "human" && msg.Role != "bot") ||
		(msg.Role == "bot" && (msg.UID() == b.card.UID || msg.By == "")) ||
		(!b.all && !slices.Contains(b.allowed, msg.MemberID) && !(msg.Role == "bot" && msg.MemberID == p.UID)) ||
		!b.addressed(msg) {
		return store.Message{}, store.ErrForbidden
	}
	return msg, nil
}

// A proactive post belongs to the current connection. It cannot reuse a
// question's receipt or address a replacement assistant with the same name.
func (r *room) authorizeShare(p *presence, d params) error {
	b := p.bots[d.AssistantID]
	if b.card.Busy || d.ReplyTo != "" || len(d.QuestionIDs) > 0 || !strings.HasPrefix(d.RequestID, "share-") || len(d.Targets) > 48 || mentioned(d.Text, b.card.Name) {
		return store.ErrForbidden
	}
	roster := r.roster()
	for _, target := range d.Targets {
		if !slices.ContainsFunc(roster, func(m member) bool {
			return m.UID == target.UID && m.Role == "bot" && m.Name == target.Name && m.UID != b.card.UID && mentioned(d.Text, m.Name)
		}) {
			return store.ErrForbidden
		}
	}
	for _, m := range roster {
		if m.Role == "bot" && mentioned(d.Text, m.Name) && !slices.ContainsFunc(d.Targets, func(target struct{ Name, UID string }) bool { return target.UID == m.UID }) {
			return store.ErrForbidden
		}
	}
	return nil
}

func (s *Server) authorizeReply(ctx context.Context, r *room, p *presence, d params) error {
	if d.Proactive {
		return r.authorizeShare(p, d)
	}
	b := p.bots[d.AssistantID]
	if d.ReplyTo == "" || d.RequestID != protocol.ReplyID(d.AssistantID, d.ReplyTo) {
		return store.ErrForbidden
	}
	ids := d.QuestionIDs
	if len(ids) == 0 {
		ids = []string{d.ReplyTo}
	}
	if ids[0] != d.ReplyTo || len(ids) > 100 {
		return store.ErrInvalid
	}
	var first store.Message
	seen := map[string]bool{}
	for i, id := range ids {
		question, err := s.question(ctx, r, p, b, id)
		if err != nil {
			return err
		}
		if seen[id] {
			return store.ErrInvalid
		}
		if i == 0 {
			first = question
		}
		seen[id] = true
	}
	// A reused display name or a newly rebound assistant cannot inherit a
	// handoff. Validate both explicit targets and tags written in the reply.
	roster := r.roster()
	for _, target := range d.Targets {
		if !slices.ContainsFunc(roster, func(m member) bool {
			return m.Role == "bot" && m.UID == target.UID && m.Name == target.Name && m.UID != b.card.UID && mentioned(d.Text, m.Name)
		}) {
			return store.ErrForbidden
		}
	}
	for _, other := range r.people {
		for _, target := range other.bots {
			if target != b && mentioned(d.Text, target.card.Name) && !target.presentAt(first) {
				return store.ErrForbidden
			}
		}
	}
	return nil
}
