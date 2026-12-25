package desktop

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/profile"
)

// Only this type is registered with Wails. Local project and CLI choices
// are validated by the controller. No raw shell or App Server RPC is exposed.
type Bridge struct{ manager *Manager }

func (m *Manager) Bridge() *Bridge { return &Bridge{m} }

type Result struct {
	Value   any    `json:"value"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

func (b *Bridge) Execute(op, key, data string) Result {
	m := b.manager
	m.mu.Lock()
	if !m.started || m.closed {
		m.mu.Unlock()
		return Result{Code: "closed", Message: "同频暂时不可用。"}
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	value, err := m.execute(op, key, json.RawMessage(data))
	if err == nil {
		return Result{Value: value}
	}
	var remote *client.Error
	if errors.As(err, &remote) {
		return Result{Message: remote.Message, Code: remote.Code}
	}
	return Result{Code: "desktop", Message: err.Error()}
}

type input struct {
	Address, Name, Title, RoomID, ServerID, Text string
	Token, ID                                    string
	Index                                        int
	Size                                         int64
	Images, Enabled, Preview                     bool
}

var unavailable = errors.New("当前群不可用，请重新选择。")
var invalid = errors.New("请检查输入。")

func (m *Manager) execute(op, key string, data json.RawMessage) (any, error) {
	var args input
	limit := 1 << 20
	if op == "assistant.local" || op == "assistant.steer" {
		limit = 70 << 20
	}
	if len(data) > limit {
		return nil, invalid
	}
	if method, ok := strings.CutPrefix(op, "assistant."); ok {
		var routing struct{ AssistantID *string }
		if json.Unmarshal(data, &routing) != nil {
			return nil, invalid
		}
		return m.assistantCommand(method, key, routing.AssistantID, data)
	}
	if json.Unmarshal(data, &args) != nil {
		return nil, invalid
	}
	switch op {
	case "openURL":
		u, err := url.Parse(args.Text)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(args.Text, "\\\r\n\t") || m.hooks.OpenURL == nil {
			return nil, invalid
		}
		return nil, m.hooks.OpenURL(u.String())
	case "state":
		return m.snapshot(), nil
	case "host", "join", "recover":
		return m.connect(op, key, args)
	case "probe":
		origin, _, err := address(args.Address, "")
		if err != nil {
			return nil, err
		}
		return client.Probe(m.ctx, origin)
	case "summaryConsent":
		var opt struct{ Enabled *bool }
		if json.Unmarshal(data, &opt) != nil || opt.Enabled == nil {
			return nil, invalid
		}
		return m.consent(*opt.Enabled)
	case "select", "home", "draft", "mute", "silent", "settings":
		m.mu.Lock()
		defer m.mu.Unlock()
		switch op {
		case "home":
			m.selectRoom("")
		case "silent":
			m.saved.Silent = !m.saved.Silent
			m.publish(true)
		case "settings":
			m.saved.Silent = !args.Enabled
			m.saved.Preview = args.Preview
			m.publish(true)
		default:
			if m.sessions[key] == nil {
				return nil, unavailable
			}
			switch op {
			case "select":
				// Explicit selection in the conversation list is a read action,
				// even if the native window's focus event hasn't arrived yet.
				m.read(key)
				m.selectRoom(key)
			case "draft":
				if utf8.RuneCountInString(args.Text) > 4000 {
					return nil, invalid
				}
				if a := m.account(key); a.Draft != args.Text {
					a.Draft = args.Text
					m.checkpoint()
				}
				return nil, nil
			case "mute":
				a := m.account(key)
				a.Muted = !a.Muted
				m.publish(true)
			}
		}
		return m.snapshotLocked(), nil
	case "quit":
		if m.hooks.Quit != nil {
			go m.hooks.Quit()
		}
		return nil, nil
	case "pick":
		return m.files.Pick(args.Images)
	case "read":
		return m.files.Read(args.Token, args.Index)
	case "drop":
		m.files.Drop(args.Token)
		return nil, nil
	case "leave", "endRoom":
		return m.leave(key, op)
	}
	m.mu.Lock()
	s := m.sessions[key]
	if s == nil || s.peer == nil || !s.online {
		m.mu.Unlock()
		return nil, unavailable
	}
	peer := s.peer
	m.mu.Unlock()
	if op == "rename" {
		value, err := peer.Call(s.ctx, op, data)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.sessions[key] != s || s.peer != peer {
			return nil, unavailable
		}
		m.account(key).Name = peer.Identity().Name
		m.publish(true)
		return value, nil
	}
	if op == "download" {
		return nil, m.files.Download(s.ctx, args.Name, args.ID, args.Size, peer.Call)
	}
	if op == "before" {
		op = "poll"
	}
	return peer.Call(s.ctx, op, data)
}

func address(input, roomID string) (string, string, error) {
	raw := strings.TrimSpace(input)
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || (u.Path != "/" && u.Path != "") {
		return "", "", invalid
	}
	roomID = strings.TrimSpace(roomID)
	if u.Fragment != "" {
		id, ok := strings.CutPrefix(u.Fragment, "room=")
		if !ok || len(id) != 10 || roomID != "" && roomID != id {
			return "", "", errors.New("请核对邀请链接和群号。")
		}
		roomID = id
	}
	origin := "http://" + u.Host
	return origin, roomID, client.ValidateOrigin(origin)
}

func (m *Manager) connect(op, key string, in input) (any, error) {
	m.joinMu.Lock()
	defer m.joinMu.Unlock()
	origin, id, err := address(in.Address, in.RoomID)
	if err != nil {
		return nil, err
	}
	var a profile.Account
	var peer *client.Client
	var raw json.RawMessage
	if op == "host" {
		if id != "" {
			return nil, errors.New("建群时请填写服务器地址。")
		}
		peer, raw, err = client.Create(m.ctx, origin, in.Name, in.Title)
	} else {
		serverID, e := client.Probe(m.ctx, origin)
		if e != nil {
			return nil, e
		}
		if op == "recover" && serverID != in.ServerID {
			return nil, errors.New("服务端身份已变化，请核对后再恢复。")
		}
		m.mu.Lock()
		for _, item := range m.saved.Accounts {
			if item.ServerID == serverID && item.RoomID == id {
				if !item.Left {
					if op == "recover" {
						m.mu.Unlock()
						return nil, errors.New("已加入该群，不能替换现有身份。")
					}
					m.selectRoom(item.Key)
					v := m.snapshotLocked()
					m.mu.Unlock()
					return v, nil
				}
				a = item
				break
			}
		}
		if op == "recover" {
			a, err = m.store.Migrate(&m.saved, key, origin, serverID, id)
		}
		m.mu.Unlock()
		if err != nil {
			return nil, err
		}
		var saved *client.Identity
		if a.Key != "" {
			saved = identity(a)
			in.Name = a.Name
		}
		if source := profile.HostSource(a.Key); op == "recover" && source != "" && saved != nil {
			peer, raw, err = client.RecoverHost(m.ctx, *saved, source)
		} else {
			peer, raw, err = client.Join(m.ctx, origin, id, in.Name, saved)
		}
	}
	if err != nil {
		return nil, err
	}
	var p page
	if json.Unmarshal(raw, &p) != nil {
		return nil, invalid
	}
	cursor, err := strconv.ParseInt(p.Cursor, 10, 64)
	if err != nil || cursor < 0 {
		return nil, invalid
	}
	who := peer.Identity()
	if a.Key == "" {
		a.Key = rand.Text()
	}
	a.Origin, a.ServerID, a.RoomID = who.Origin, who.ServerID, who.RoomID
	a.Name, a.Secret, a.MemberID, a.Title = who.Name, who.Secret, p.UID, p.Title
	a.Cursor, a.Left, a.Unread, a.Mention = cursor, false, 0, false
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, context.Canceled
	}
	if prev := m.account(a.Key); prev != nil {
		*prev = a
	} else {
		m.saved.Accounts = append(m.saved.Accounts, a)
	}
	s := m.attach(a.Key)
	s.open(peer, &p)
	m.selectRoom(a.Key)
	m.wg.Add(1)
	go func() { defer m.wg.Done(); m.follow(s, a.Key, cursor) }()
	return m.snapshotLocked(), nil
}

func (m *Manager) leave(key, op string) (any, error) {
	m.joinMu.Lock()
	defer m.joinMu.Unlock()
	m.mu.Lock()
	s := m.sessions[key]
	if s == nil {
		m.mu.Unlock()
		return nil, unavailable
	}
	peer, online, owner := s.peer, s.online, s.owner
	m.mu.Unlock()
	// A rejected room closure must leave the active binding intact.
	if op == "endRoom" {
		if !online || peer == nil || !owner {
			return nil, unavailable
		}
		if _, err := peer.Call(s.ctx, op, json.RawMessage("{}")); err != nil {
			return nil, err
		}
	}
	var warning string
	m.mu.Lock()
	s.leaving = true
	slots := slices.Clone(s.assistants)
	m.mu.Unlock()
	for _, slot := range slots {
		if err := slot.controller.Leave(); err != nil {
			if op != "endRoom" {
				m.mu.Lock()
				s.leaving = false
				m.mu.Unlock()
				return nil, err
			}
			warning = "群聊已解散，本机助手存档清除失败。"
		}
	}
	if op == "leave" && peer != nil && online {
		_, _ = peer.Call(s.ctx, op, json.RawMessage("{}"))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if warning != "" {
		m.warning = warning
	}
	m.worker.Offline(key)
	s.cancel()
	delete(m.sessions, key)
	a := m.account(key)
	a.Left, a.Draft, a.Unread, a.Mention = true, "", 0, false
	if m.saved.Current == key {
		m.choose()
	}
	if m.focused && !m.home {
		m.read(m.saved.Current)
	}
	m.publish(true)
	return m.snapshotLocked(), nil
}

func (m *Manager) snapshot() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

func (m *Manager) snapshotLocked() map[string]any {
	groups := []map[string]any{}
	old := []map[string]string{}
	var active map[string]any
	display := ""
	for _, a := range m.saved.Accounts {
		s := m.sessions[a.Key]
		if s == nil {
			continue
		}
		faces := []string{}
		for _, mem := range s.members {
			if len(faces) == 4 {
				break
			}
			faces = append(faces, mem.Name)
		}
		g := map[string]any{
			"key": a.Key, "title": a.Title, "roomId": a.RoomID, "me": a.Name,
			"address": strings.TrimPrefix(a.Origin, "http://"), "online": s.online,
			"problem": s.problem, "unread": a.Unread, "mention": a.Mention, "muted": a.Muted,
			"preview": s.preview, "ts": s.ts, "draft": a.Draft, "faces": faces,
		}
		groups = append(groups, g)
		if m.saved.Current == a.Key {
			display = a.Name
			if m.home {
				continue
			}
			active = map[string]any{"assistants": s.statuses()}
			for k, v := range g {
				active[k] = v
			}
			active["uid"] = a.MemberID
			if key, err := client.PublicKey(a.Secret); err == nil {
				active["publicKey"] = key
			}
			active["owner"] = s.owner
			active["members"] = append([]member{}, s.members...)
			active["messages"] = append([]json.RawMessage{}, s.messages...)
			active["discussionRevision"] = s.discussionRevision
			active["cursor"] = strconv.FormatInt(a.Cursor, 10)
		}
	}
	for _, a := range m.legacy {
		if a.Left || m.account(a.Key) != nil {
			continue
		}
		old = append(old, map[string]string{"key": a.Key, "title": a.Title, "name": a.Name, "roomId": a.RoomID, "address": strings.TrimPrefix(a.Origin, "http://")})
	}
	return map[string]any{"revision": m.revision, "worker": m.worker.Status(), "groups": groups, "active": active, "legacy": old, "display": display, "warning": m.warningLocked(), "silent": m.saved.Silent, "preview": m.saved.Preview}
}
