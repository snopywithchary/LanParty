// Package desktop owns the group sessions. The WebView is a replaceable view.
package desktop

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"errors"
	"slices"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/files"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/store"
	"tongpin.local/lan/internal/desktop/summary"
	"tongpin.local/lan/internal/desktop/wake"
)

type Hooks struct {
	OpenURL         func(string) error
	ShowAssistant   func()
	AssistantNotice func(key, id, name, kind string)

	Changed   func(revision uint64)
	Badge     func(unread int)
	Notify    func(key, title string, unread int, mention bool, preview string)
	Quit      func()
	Dialogs   files.Dialogs
	TestCLI   string
	ShareHome string
}

type Manager struct {
	sharing                        sharing
	dir                            string
	worker                         *summary.Worker
	saveMu                         sync.Mutex
	bindings                       *store.DB
	target                         assistantTarget
	mu                             sync.Mutex
	joinMu                         sync.Mutex
	ctx                            context.Context
	stop                           context.CancelFunc
	wg                             sync.WaitGroup
	hooks                          Hooks
	files                          *files.Service
	store                          *profile.Store
	saved                          profile.State
	legacy                         []profile.LegacyAccount
	sessions                       map[string]*session
	revision                       uint64
	focused, home, started, closed bool
	warning                        string
	saveFailed                     bool
	volatile                       bool
	changed                        chan struct{}
	dirty                          chan struct{}
	done                           chan struct{}
	closeErr                       error
}

type session struct {
	assistants         []*localAssistant
	leaving            bool
	ctx                context.Context
	cancel             context.CancelFunc
	peer               *client.Client
	online, owner      bool
	problem            string
	members            []member
	progress           json.RawMessage
	messages           []json.RawMessage
	discussionRevision uint64
	preview            string
	ts                 int64
}

type member = wake.Member

type page struct {
	Discussion                      *wake.DiscussionChange
	Title, Me, UID, Cursor, Problem string
	Owner                           bool
	Online                          *bool
	Live                            bool
	Progress                        json.RawMessage
	Members                         []member
	Messages                        []json.RawMessage
}

func New(dir string, hooks Hooks) *Manager {
	ctx, stop := context.WithCancel(context.Background())
	return &Manager{ctx: ctx, stop: stop, hooks: hooks, files: files.New(hooks.Dialogs),
		dir:   dir,
		store: profile.Open(dir), sessions: make(map[string]*session), changed: make(chan struct{}, 1), dirty: make(chan struct{}, 1), done: make(chan struct{})}
}

func (m *Manager) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.closed {
		return
	}
	m.started = true
	state, err := m.store.Load()
	if err != nil {
		m.volatile = true
		m.warning = "无法读取受保护的群身份，仅本次使用，原文件已保留。"
	} else {
		m.saved = state
		m.warning = strings.Join(state.Warnings, " ")
	}
	m.bindings, err = store.Open(m.dir)
	if err != nil {
		m.warning += " 本机助手数据库不可用，已保留原记录。"
	}
	m.startSummary()
	m.startSharing()
	m.legacy, err = m.store.Legacy()
	if err != nil {
		m.warning += " 旧群身份读取失败，请核对原账户和文件。"
	}
	for _, a := range m.saved.Accounts {
		if a.Left {
			continue
		}
		s := m.attach(a.Key)
		m.wg.Add(1)
		go m.resume(s, a)
	}
	if m.sessions[m.saved.Current] == nil {
		m.choose()
	}
	go m.pump()
	m.publish(false)
}

func (m *Manager) attach(key string) *session {
	ctx, cancel := context.WithCancel(m.ctx)
	s := &session{ctx: ctx, cancel: cancel, problem: "正在连接群聊…"}
	m.sessions[key] = s
	if a := m.account(key); a != nil && a.MemberID != "" && a.ServerID != "" && m.bindings != nil {
		ids, err := m.bindings.Assistants(*a)
		if err != nil {
			m.warning += " " + a.Title + " 的助手迁移失败，旧记录已保留。"
		}
		for _, id := range ids {
			m.addAssistant(s, *a, id)
		}
	}
	return s
}

func (m *Manager) account(key string) *profile.Account {
	for i := range m.saved.Accounts {
		a := &m.saved.Accounts[i]
		if a.Key == key {
			return a
		}
	}
	return nil
}

func (m *Manager) choose() {
	m.saved.Current = ""
	for _, a := range m.saved.Accounts {
		if !a.Left {
			m.saved.Current = a.Key
			break
		}
	}
}

// Revisions are invalidations. Slow or hidden windows need only the newest
// revision. History and unread state are updated before anything is emitted.
func (m *Manager) publish(persist bool) {
	m.revision++
	select {
	case m.changed <- struct{}{}:
	default:
	}
	if persist {
		m.checkpoint()
	}
}
func (m *Manager) checkpoint() {
	select {
	case m.dirty <- struct{}{}:
	default:
	}
}

func (m *Manager) save() error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	if m.volatile {
		m.mu.Unlock()
		return nil
	}
	state := m.saved
	state.Accounts = append([]profile.Account(nil), state.Accounts...)
	m.mu.Unlock()
	err := m.store.Save(state)
	m.mu.Lock()
	if m.saveFailed != (err != nil) {
		m.saveFailed = err != nil
		if !m.closed {
			m.publish(false)
		}
	}
	m.mu.Unlock()
	return err
}

func (m *Manager) warningLocked() string {
	if !m.saveFailed {
		return m.warning
	}
	return strings.TrimSpace(m.warning + " 本机身份或草稿保存失败，最近的更改尚未保存。")
}

func (m *Manager) pump() {
	defer close(m.done)
	var timer *time.Timer
	var tick <-chan time.Time
	last := -1
	for {
		select {
		case <-m.ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			m.stopSharing()
			m.worker.Close()
			m.wg.Wait()
			m.closeErr = m.save()
			if m.bindings != nil {
				m.closeErr = errors.Join(m.closeErr, m.bindings.Close())
			}
			return
		case <-m.dirty:
			if tick == nil {
				timer = time.NewTimer(180 * time.Millisecond)
				tick = timer.C
			}
		case <-tick:
			tick = nil
			_ = m.save()
		case <-m.changed:
			m.refreshSharing()
			m.mu.Lock()
			rev := m.revision
			n := 0
			for _, a := range m.saved.Accounts {
				if !a.Left && !a.Muted {
					n += a.Unread
				}
			}
			m.mu.Unlock()
			if n != last && m.hooks.Badge != nil {
				last = n
				m.hooks.Badge(n)
			}
			if m.hooks.Changed != nil {
				m.hooks.Changed(rev)
			}
		}
	}
}

func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	m.stop()
	started := m.started
	m.mu.Unlock()
	if !started {
		return nil
	}
	<-m.done
	return m.closeErr
}

// NotificationPolicy is rechecked as the shell displays a queued banner.
// A group may have been opened, muted or left since the message arrived.
func (m *Manager) NotificationPolicy(key string) (enabled, preview bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if account, id, ok := strings.Cut(key, "/"); ok {
		a := m.account(account)
		s := m.sessions[account]
		if m.closed || m.saved.Silent || a == nil || a.Left || a.Muted || s == nil {
			return false, false
		}
		b := s.slot(id)
		return b != nil && b.status.Enabled, false
	}
	a := m.account(key)
	if m.closed || m.saved.Silent || a == nil || a.Left || a.Muted || a.Unread == 0 {
		return false, false
	}
	return true, m.saved.Preview
}

func (m *Manager) Focus(focused bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.focused = focused
	if focused && !m.closed && !m.home && m.read(m.saved.Current) {
		m.publish(true)
	}
}
func (m *Manager) read(key string) bool {
	if a := m.account(key); a != nil && a.Unread > 0 {
		a.Unread = 0
		a.Mention = false
		return true
	}
	return false
}

func (m *Manager) Activate(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.sessions[key] == nil {
		return
	}
	m.selectRoom(key)
}
func (m *Manager) selectRoom(key string) {
	m.home = key == ""
	if !m.home {
		m.saved.Current = key
		if m.focused {
			m.read(key)
		}
	}
	m.publish(true)
}

func identity(a profile.Account) *client.Identity {
	return &client.Identity{Origin: a.Origin, ServerID: a.ServerID, RoomID: a.RoomID, Name: a.Name, Secret: a.Secret}
}

func (m *Manager) resume(s *session, a profile.Account) {
	defer m.wg.Done()
	for s.ctx.Err() == nil {
		peer, raw, err := client.Join(s.ctx, a.Origin, a.RoomID, a.Name, identity(a))
		if err == nil {
			var p page
			err = json.Unmarshal(raw, &p)
			seq, bad := strconv.ParseInt(p.Cursor, 10, 64)
			if err != nil || bad != nil || p.UID != a.MemberID || seq < a.Cursor {
				m.problem(a.Key, s, "群身份或历史进度不一致，请核对服务端和备份。")
				return
			}
			m.mu.Lock()
			if s.ctx.Err() != nil {
				m.mu.Unlock()
				return
			}
			// The subscription replays everything after the checkpoint, including
			// the overlapping tail of the join page. Keep only its older prefix.
			if count := seq - a.Cursor; count > 0 {
				p.Messages = p.Messages[:max(0, len(p.Messages)-int(count))]
			}
			s.open(peer, &p)
			m.account(a.Key).Title = p.Title
			m.publish(false)
			m.mu.Unlock()
			m.follow(s, a.Key, a.Cursor)
			return
		}
		if client.IsTerminal(err) {
			m.problem(a.Key, s, err.Error())
			return
		}
		m.problem(a.Key, s, "正在重新连接…")
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *session) open(peer *client.Client, p *page) {
	s.peer = peer
	s.owner = p.Owner
	s.members = p.Members
	s.progress = p.Progress
	s.messages = p.Messages
	if len(p.Messages) > 0 {
		var last message
		if json.Unmarshal(p.Messages[len(p.Messages)-1], &last) == nil {
			s.describe(last)
		}
	}
	s.problem = "正在同步群消息…"
}

func (m *Manager) problem(key string, s *session, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[key] != s || s.ctx.Err() != nil {
		return
	}
	s.online = false
	m.worker.Offline(key)
	s.problem = msg
	m.publish(false)
}

func (m *Manager) follow(s *session, key string, since int64) {
	err := s.peer.Follow(s.ctx, strconv.FormatInt(since, 10), func(raw json.RawMessage) {
		var p page
		if json.Unmarshal(raw, &p) == nil {
			m.apply(key, s, p)
		}
	})
	if err != nil {
		m.problem(key, s, err.Error())
	}
}

type message struct {
	UID, From, Text, Cursor string
	TS                      int64
	Files                   []struct{ Type string }
}

func (s *session) describe(msg message) {
	if msg.TS >= s.ts {
		text := strings.Join(strings.Fields(msg.Text), " ")
		if text == "" && len(msg.Files) > 0 {
			text = "[文件]"
			if strings.HasPrefix(msg.Files[0].Type, "image/") {
				text = "[图片]"
			}
		}
		s.preview = msg.From + "：" + text
		if runes := []rune(s.preview); len(runes) > 80 {
			s.preview = string(runes[:80]) + "…"
		}
		s.ts = msg.TS
	}
}

func mention(text, name string) bool {
	word := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsNumber(c) || strings.ContainsRune("_.-", c) }
	r := []rune(text)
	for i, c := range r {
		if c != '@' || (i > 0 && (word(r[i-1]) || r[i-1] == '+' || r[i-1] == '@')) {
			continue
		}
		j := i + 1
		for j < len(r) && word(r[j]) {
			j++
		}
		if j > i+1 && string(r[i+1:j]) == name {
			return true
		}
	}
	return false
}

// Do not alert for replay. A new connection always catches up before online=true.
func (m *Manager) apply(key string, s *session, p page) {
	m.mu.Lock()
	if m.closed || m.sessions[key] != s {
		m.mu.Unlock()
		return
	}
	a := m.account(key)
	if p.Members != nil {
		s.members = p.Members
		s.progress = p.Progress
	}
	alert, dirty := false, false
	var live []wake.Message
	for _, raw := range p.Messages {
		var msg message
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		seq, err := strconv.ParseInt(msg.Cursor, 10, 64)
		if err != nil || seq <= a.Cursor {
			continue
		}
		s.describe(msg)
		if p.Live && s.online && len(s.assistants) > 0 {
			var event wake.Message
			if json.Unmarshal(raw, &event) == nil {
				live = append(live, event)
			}
		}
		a.Cursor = seq
		dirty = true
		if msg.UID != a.MemberID && (m.home || m.saved.Current != key || !m.focused) {
			a.Unread++
			a.Mention = a.Mention || mention(msg.Text, a.Name)
			alert = s.online && !m.saved.Silent && !a.Muted
		}
		s.messages = append(s.messages, raw)
		if len(s.messages) > 100 {
			s.messages[0] = nil
			s.messages = s.messages[1:]
		}
	}
	if p.Online != nil {
		s.online = *p.Online
		s.problem = p.Problem
		if s.online && s.peer != nil {
			m.worker.Online(key, s.peer)
		} else {
			m.worker.Offline(key)
		}
	}
	// The open discussion need not appear in this session's 100 recent messages.
	if p.Discussion != nil || (p.Online != nil && *p.Online) {
		s.discussionRevision++
	}
	m.publish(dirty)
	title, n, at := a.Title, a.Unread, a.Mention
	preview := ""
	if m.saved.Preview {
		preview = s.preview
	}
	bots := slices.Clone(s.assistants)
	m.mu.Unlock()
	for _, b := range bots {
		bot := b.controller
		if bot == nil {
			continue
		}
		if d := p.Discussion; d != nil {
			bot.Discussion(d.ID, d.State)
		}

		if p.Online != nil {
			if *p.Online {
				bot.Online(s.peer)
			} else {
				bot.Offline()
			}
		}
		for _, event := range live {
			bot.Accept(event)
		}
	}
	if alert && m.hooks.Notify != nil {
		m.hooks.Notify(key, title, n, at, preview)
	}
}
