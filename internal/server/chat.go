// Package server coordinates the Windows LAN server's authenticated group operations.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

type member struct {
	Name           string `json:"name"`
	UID            string `json:"uid"`
	Role           string `json:"role"`
	Owner          bool   `json:"owner"`
	By             string `json:"by,omitempty"`
	Project        string `json:"project,omitempty"`
	Responsibility string `json:"responsibility,omitempty"`
	Busy           bool   `json:"busy,omitempty"`
}

type presence struct {
	member
	seen     time.Time
	lastSent time.Time
	stream   *stream
	bots     map[string]*binding
}

type message struct {
	DiscussionID    string          `json:"discussionId"`
	DiscussionState string          `json:"discussionState,omitempty"`
	ID              string          `json:"id"`
	Cursor          string          `json:"cursor"`
	TS              int64           `json:"ts"`
	UID             string          `json:"uid"`
	From            string          `json:"from"`
	Role            string          `json:"role"`
	By              string          `json:"by,omitempty"`
	Kind            string          `json:"kind"`
	Text            string          `json:"text"`
	ReplyTo         string          `json:"replyTo"`
	RequestID       string          `json:"requestId,omitempty"`
	Files           []store.File    `json:"files,omitempty"`
	Assistants      json.RawMessage `json:"assistants,omitempty"`
}

func cursor(n int64) string { return strconv.FormatInt(n, 10) }

func public(m store.Message) message {
	uid := m.UID()
	return message{DiscussionID: m.Root(), DiscussionState: m.DiscussionState, ID: m.ID, Cursor: cursor(m.Seq), TS: m.TS, UID: uid, From: m.From, Role: m.Role, By: m.By, Kind: "message", Text: m.Text, ReplyTo: m.ReplyTo, RequestID: m.RequestID, Files: m.Files, Assistants: m.Assistants}
}

type event struct {
	Progress   []progressState   `json:"progress"`
	Discussion *store.Discussion `json:"discussion,omitempty"`
	Type       string            `json:"type"`
	Cursor     string            `json:"cursor,omitempty"`
	Members    []member          `json:"members,omitempty"`
	Message    *message          `json:"message,omitempty"`
}

// A bounded queue never delays a commit. A slow reader must reconnect and
// request history after its last contiguous cursor.
type stream struct {
	events chan event
	// A replacement must reach the old client even if its event queue is
	// full. Closing without a terminal event allows a normal reconnect.
	stop       chan event
	stopWorker func()
}

func (p *presence) detach() {
	if p.stream != nil {
		if p.stream.stopWorker != nil {
			p.stream.stopWorker()
		}
		close(p.stream.stop)
		p.stream = nil
	}
}

type room struct {
	progress     map[progressKey]progressState
	operations   map[string]string
	operationIDs []string
	mu           sync.Mutex
	group        store.Group
	people       map[string]*presence
	seq          int64
}

func (r *room) roster() []member {
	list := make([]member, 0, len(r.people))
	for _, p := range r.people {
		list = append(list, p.member)
		for _, b := range p.bots {
			list = append(list, b.card)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

func (r *room) broadcast(e event) {
	lostBot := false
	for _, p := range r.people {
		if p.stream == nil {
			continue
		}
		select {
		case p.stream.events <- e:
		default:
			p.detach()
			if len(p.bots) > 0 {
				p.bots = nil
				lostBot = true
			}
		}
	}
	if lostBot {
		r.changed()
	}
}
func (r *room) changed() {
	r.broadcast(event{Type: "members", Members: r.roster(), Progress: r.progressSnapshot()})
}

func (s *Server) expire(now time.Time) {
	s.rooms.Range(func(_, v any) bool {
		r := v.(*room)
		r.mu.Lock()
		changed := false
		for uid, p := range r.people {
			if p.stream == nil && now.Sub(p.seen) > 70*time.Second {
				s.scheduler.Disconnect(r.group.ID, uid)
				delete(r.people, uid)
				changed = true
			}
		}
		if changed {
			r.changed()
		}
		r.mu.Unlock()
		return true
	})
}

var (
	errFast    = errors.New("rate")
	errOffline = errors.New("offline")
	errTaken   = errors.New("taken")
	errFull    = errors.New("full")
)

// A room is cached only after the persistent group and watermark are known.
// The server is the exclusive writer of this directory.
func (s *Server) room(ctx context.Context, id string) (*room, error) {
	if v, ok := s.rooms.Load(id); ok {
		return v.(*room), nil
	}
	g, err := s.db.Group(ctx, id)
	if err != nil {
		return nil, err
	}
	if g.Ended {
		return nil, store.ErrEnded
	}
	n, err := s.db.LatestSeq(ctx, id)
	if err != nil {
		return nil, err
	}
	v, _ := s.rooms.LoadOrStore(id, &room{group: g, people: make(map[string]*presence), seq: n})
	return v.(*room), nil
}

type params struct {
	Sequence       int64
	Source         string                       `json:"source"`
	Update         bool                         `json:"update"`
	State          string                       `json:"state"`
	AssistantID    string                       `json:"assistantId"`
	Title          string                       `json:"title"`
	Name           string                       `json:"name"`
	Text           string                       `json:"text"`
	ReplyTo        string                       `json:"replyTo"`
	RequestID      string                       `json:"requestId"`
	AsBot          bool                         `json:"asBot"`
	Proactive      bool                         `json:"proactive"`
	Role           string                       `json:"role"`
	Files          []string                     `json:"files"`
	Since          string                       `json:"since"`
	Before         string                       `json:"before"`
	Quote          string                       `json:"quote"`
	Limit          int                          `json:"limit"`
	ID             string                       `json:"id"`
	Version        string                       `json:"version"`
	Project        string                       `json:"project"`
	Responsibility string                       `json:"responsibility"`
	AllMembers     bool                         `json:"allMembers"`
	Allowed        []string                     `json:"allowed"`
	Busy           bool                         `json:"busy"`
	QuestionIDs    []string                     `json:"questionIds"`
	Targets        []struct{ Name, UID string } `json:"targets"`
}

func (s *Server) dispatch(ctx context.Context, req *protocol.Request) (any, error) {
	var d params
	switch req.Action {
	case "operation.status", "rename", "discussion.get", "discussion.set", "discussion.state", "create", "owner.verifySource", "join", "poll", "send", "receipt", "endRoom", "leave", "bot", "bot.busy", "bot.progress", "fileStart", "filePut", "fileDrop", "fileGet", "context.get":
		if len(req.Data) > 0 && json.Unmarshal(req.Data, &d) != nil {
			return nil, store.ErrInvalid
		}
		if d.Role != "" && d.Role != "human" || d.Proactive && (!d.AsBot || req.Action != "send") {
			return nil, store.ErrForbidden
		}
		if d.AsBot {
			switch req.Action {
			case "operation.status", "send", "receipt", "fileStart", "filePut", "fileDrop", "fileGet", "context.get":
			default:
				return nil, store.ErrForbidden
			}
		}
	}
	uid := req.MemberID
	if req.Action == "create" {
		if req.RoomID != "" {
			return nil, store.ErrInvalid
		}
		name := store.NormalizeName(d.Name)
		g, err := s.db.CreateGroup(ctx, d.Title, uid, name)
		if err != nil {
			return nil, err
		}
		p := &presence{member: member{Name: name, UID: uid, Role: "human", Owner: true}, seen: time.Now()}
		s.rooms.Store(g.ID, &room{group: g, people: map[string]*presence{uid: p}})
		return map[string]string{"roomId": g.ID}, nil
	}
	r, err := s.room(ctx, req.RoomID)
	if err != nil {
		return nil, err
	}
	// Joining, taking a WS snapshot and publishing commits all observe this
	// lock. A message is covered by either the subscription watermark or an event.
	r.mu.Lock()
	if d.AsBot && !r.group.Ended {
		p := r.people[uid]
		if p == nil {
			r.mu.Unlock()
			return nil, errOffline
		}
		b := p.bots[d.AssistantID]
		if b == nil || b.version != d.Version {
			r.mu.Unlock()
			return nil, store.ErrForbidden
		}
		if req.Action == "context.get" {
			if _, err := s.question(ctx, r, p, b, d.ID); err != nil {
				r.mu.Unlock()
				return nil, err
			}
		}
	}
	// Authorize expensive reads at request start, then let the room continue
	// to accept messages and progress queries while documents are scanned.
	switch req.Action {
	case "history.search", "history.facets", "history.locate", "history.progress", "context.get", "fileGet", "knowledge.search":
		p := r.people[uid]
		ended := r.group.Ended
		if p != nil {
			p.seen = time.Now()
		}
		r.mu.Unlock()
		if ended {
			return nil, store.ErrEnded
		}
		if p == nil {
			return nil, errOffline
		}
		return s.readArchive(ctx, req)
	}
	defer r.mu.Unlock()
	if r.group.Ended {
		return nil, store.ErrEnded
	}
	// A 1.0.4 host must match both the authenticated owner and the exact
	// imported group before join creates any presence or membership.
	if req.Action == "owner.verifySource" {
		if uid != r.group.OwnerID {
			return nil, store.ErrForbidden
		}
		if err := s.db.VerifyHostSource(ctx, req.RoomID, d.Source); err != nil {
			return nil, err
		}
		return true, nil
	}
	p := r.people[uid]
	if req.Action == "join" {
		name := store.NormalizeName(d.Name)
		if !store.ValidName(name) {
			return nil, store.ErrInvalid
		}
		if p != nil && p.Name != name {
			return nil, errTaken
		}
		if p == nil {
			if len(r.people) >= 48 {
				return nil, errFull
			}
			for _, other := range r.roster() {
				if strings.EqualFold(name, other.Name) {
					return nil, errTaken
				}
			}
			g, err := s.db.JoinGroup(ctx, r.group.ID, uid, name)
			if err != nil {
				return nil, err
			}
			p = &presence{member: member{Name: name, UID: uid, Role: "human", Owner: uid == g.OwnerID}}
			r.people[uid] = p
			r.changed()
		}
	}
	if p == nil {
		return nil, errOffline
	}
	p.seen = time.Now()
	sender := store.Sender{GroupID: r.group.ID, MemberID: uid, Role: "human"}
	uploadOwner := uid
	if d.AsBot {
		sender.Role = "bot"
		uploadOwner = store.AssistantUploadOwner(uid, d.AssistantID, d.Version)
	}
	switch req.Action {
	case "operation.status":
		return s.operationStatus(ctx, r, p, d)
	case "rename":
		name := store.NormalizeName(d.Name)
		if d.AsBot || !store.ValidName(name) {
			return nil, store.ErrInvalid
		}
		for _, other := range r.roster() {
			if (other.Role != "human" || other.UID != uid) && strings.EqualFold(name, other.Name) {
				return nil, errTaken
			}
		}
		if _, err := s.db.JoinGroup(ctx, r.group.ID, uid, name); err != nil {
			return nil, err
		}
		p.Name = name
		for _, bot := range p.bots {
			bot.card.By = name
		}
		r.changed()
		return name, nil
	case "discussion.get", "discussion.state":
		q, e := s.db.FindMessage(ctx, req.RoomID, d.ID)
		if e != nil {
			return nil, e
		}
		state, e := s.db.Discussion(ctx, req.RoomID, q.Root())
		if e != nil {
			return nil, e
		}
		if req.Action == "discussion.state" {
			return state, nil
		}
		start, e := s.db.FindMessage(ctx, req.RoomID, q.Root())
		if e != nil {
			return nil, e
		}
		var after int64
		if d.Since != "" {
			after, e = strconv.ParseInt(d.Since, 10, 64)
			if e != nil || after < 0 {
				return nil, store.ErrInvalid
			}
		}
		rows, e := s.db.DiscussionPage(ctx, req.RoomID, q.Root(), after)
		if e != nil {
			return nil, e
		}
		list := make([]message, 0, len(rows))
		for _, m := range rows {
			v := public(m)
			v.Assistants = nil
			list = append(list, v)
		}
		out := map[string]any{"id": state.Root, "state": state.State, "messages": list, "canControl": uid == start.MemberID || p.Owner}
		if len(list) >= 100 {
			out["next"] = list[len(list)-1].Cursor
		}
		return out, nil
	case "discussion.set":
		state, e := s.db.ControlDiscussion(ctx, req.RoomID, d.ID, uid, r.group.OwnerID, d.State)
		if e != nil {
			return nil, e
		}
		r.broadcast(event{Type: "discussion", Discussion: &state})
		return state, nil
	case "bot.progress":
		return s.setProgress(ctx, r, p, d)
	case "bot", "bot.busy":
		return r.configureBot(p, req.Action, d)
	case "fileStart", "filePut", "fileDrop":
		return s.files.Call(ctx, req.RoomID, uploadOwner, req.Action, req.Data)
	case "join", "poll":
		return r.page(ctx, s.db, p, d)
	case "leave":
		p.detach()
		s.scheduler.Disconnect(r.group.ID, uid)
		delete(r.people, uid)
		r.changed()
		return true, nil
	case "endRoom":
		if err := s.db.EndGroup(ctx, r.group.ID, uid); err != nil {
			return nil, err
		}
		r.group.Ended = true
		for memberID := range r.people {
			s.scheduler.Disconnect(r.group.ID, memberID)
		}
		s.index.Forget(r.group.ID)
		r.broadcast(event{Type: "ended"})
		clear(r.people)
		return true, nil
	case "receipt":
		m, err := s.db.Receipt(ctx, sender, d.RequestID)
		if errors.Is(err, store.ErrMissing) || err == nil && d.AsBot && (m.AssistantID != d.AssistantID || m.BotVersion != d.Version) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return public(m), nil
	case "send":
		in := store.Input{Sender: sender, RequestID: d.RequestID, Text: d.Text, ReplyTo: d.ReplyTo, From: p.Name}
		if d.AsBot {
			if err := s.authorizeReply(ctx, r, p, d); err != nil {
				return nil, err
			}
			b := p.bots[d.AssistantID]
			in.From, in.By, in.BotVersion, in.AssistantID = b.card.Name, p.Name, b.version, d.AssistantID
		} else if time.Since(p.lastSent) < 180*time.Millisecond {
			if _, err := s.db.Receipt(ctx, sender, d.RequestID); errors.Is(err, store.ErrMissing) {
				return nil, errFast
			} else if err != nil {
				return nil, err
			}
		}
		parts, err := s.files.Resolve(ctx, req.RoomID, uploadOwner, d.Files)
		if err != nil {
			return nil, err
		}
		in.Files = parts
		if strings.Contains(in.Text, "@") {
			r.snapshotBots(&in)
		}
		m, err := s.db.Send(ctx, in)
		if err != nil {
			return nil, err
		}
		s.files.Published(req.RoomID, uploadOwner, d.Files)
		msg := public(m)
		if m.Seq > r.seq {
			if !d.AsBot {
				p.lastSent = time.Now()
			}
			r.seq = m.Seq
			r.broadcast(event{Type: "message", Message: &msg})
			r.trackMentions(m, d)
			if m.DiscussionState != "" {
				r.broadcast(event{Type: "discussion", Discussion: &store.Discussion{Root: m.Root(), State: m.DiscussionState}})
			}
		}
		return msg, nil
	default:
		return s.updateArchive(ctx, r, p, req)
	}
}

func (r *room) page(ctx context.Context, db *store.Store, p *presence, d params) (any, error) {
	if d.Before != "" && d.Since != "" {
		return nil, store.ErrInvalid
	}
	var before int64
	var rows []store.Message
	var err error
	if d.Since != "" {
		after, e := strconv.ParseInt(d.Since, 10, 64)
		if e != nil || after < 0 || after > r.seq {
			return nil, store.ErrInvalid
		}
		rows, err = db.History(ctx, r.group.ID, after)
	} else {
		if d.Before != "" {
			before, err = strconv.ParseInt(d.Before, 10, 64)
			if err != nil || before < 1 {
				return nil, store.ErrInvalid
			}
		}
		if d.Limit == 0 {
			d.Limit = 100
		}
		rows, err = db.Before(ctx, r.group.ID, before, d.Limit)
	}
	if err != nil {
		return nil, err
	}
	messages := make([]message, 0, len(rows))
	for _, m := range rows {
		messages = append(messages, public(m))
	}
	result := map[string]any{
		"roomId": r.group.ID, "title": r.group.Title, "me": p.Name, "uid": p.UID, "owner": p.Owner,
		"members": r.roster(), "cursor": cursor(r.seq), "messages": messages,
	}
	if len(p.bots) > 0 {
		names := map[string]string{}
		for id, b := range p.bots {
			names[id] = b.card.Name
			if len(p.bots) == 1 {
				result["bot"] = b.card.Name
			}
		}
		result["bots"] = names
	}
	if len(rows) > 0 && rows[0].Seq > 1 {
		result["next"] = cursor(rows[0].Seq)
	}
	if d.Quote != "" {
		q, err := db.FindMessage(ctx, r.group.ID, d.Quote)
		if err != nil {
			return nil, err
		}
		if before == 0 || q.Seq < before {
			result["quote"] = public(q)
		}
	}
	return result, nil
}
