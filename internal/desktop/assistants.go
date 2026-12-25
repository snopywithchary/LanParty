package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"tongpin.local/lan/internal/desktop/assistant"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/protocol"
)

type localAssistant struct {
	id, thread string
	cancel     context.CancelFunc
	controller *assistant.Controller
	status     assistant.Status
	remembered bool
}
type assistantTarget struct {
	Key      string `json:"key"`
	ID       string `json:"assistantId"`
	Revision uint64 `json:"revision"`
}

func (s *session) statuses() []assistant.Status {
	out := []assistant.Status{}
	for _, slot := range s.assistants {
		if slot.remembered || slot.status.Name != "" || slot.status.Blocked {
			out = append(out, slot.status)
		}
	}
	return out
}
func (s *session) enabled() bool {
	for _, slot := range s.assistants {
		if slot.status.Registered && slot.status.Enabled {
			return true
		}
	}
	return false
}
func (s *session) byThread(thread string) *localAssistant {
	if thread != "" {
		for _, slot := range s.assistants {
			if slot.thread == thread {
				return slot
			}
		}
	}
	return nil
}
func (s *session) slot(id string) *localAssistant {
	for _, slot := range s.assistants {
		if slot.id == id {
			return slot
		}
	}
	return nil
}

// All access to the set, status copies and thread claims is under Manager.mu.
// No controller method that waits for work may run while that lock is held.
func (m *Manager) addAssistant(s *session, a profile.Account, id string) *localAssistant {
	ctx, cancel := context.WithCancel(s.ctx)
	b := &localAssistant{id: id, cancel: cancel, status: assistant.Status{ID: id, State: "off"}}
	b.controller = assistant.New(ctx, m.bindings.Slot(a, id), a, assistant.Hooks{
		ID: id, TestCLI: m.hooks.TestCLI,
		Reserve: func(thread string) bool { return m.reserve(b, thread) },
		Members: func() []member {
			m.mu.Lock()
			defer m.mu.Unlock()
			return slices.Clone(s.members)
		},
		Changed: func(st assistant.Status, remembered bool) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.sessions[a.Key] == s && !m.closed && s.slot(id) == b {
				b.status, b.remembered = st, remembered
				m.publish(false)
			}
		},
		Event: func(kind string) {
			m.mu.Lock()
			if m.closed || m.sessions[a.Key] != s || s.slot(id) != b {
				m.mu.Unlock()
				return
			}
			m.publish(false)
			current := m.account(a.Key)
			notify := current != nil && !current.Muted && !m.saved.Silent && m.hooks.AssistantNotice != nil
			name := b.status.Name
			m.mu.Unlock()
			if notify {
				switch kind {
				case "approval", "question", "error", "localDone":
					m.hooks.AssistantNotice(a.Key, id, name, kind)
				}
			}
		},
	})
	s.assistants = append(s.assistants, b)
	m.wg.Add(1)
	go func() { defer m.wg.Done(); b.controller.Run() }()
	if s.online && s.peer != nil {
		b.controller.Online(s.peer)
	}
	return b
}

func (m *Manager) reserve(b *localAssistant, thread string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if thread != "" {
		for _, s := range m.sessions {
			if other := s.byThread(thread); other != nil && other != b {
				return false
			}
		}
	}
	b.thread = thread
	return true
}

func (m *Manager) assistantList() any {
	m.mu.Lock()
	defer m.mu.Unlock()
	groups := []any{}
	for _, a := range m.saved.Accounts {
		s := m.sessions[a.Key]
		if s == nil || s.leaving || a.Left {
			continue
		}
		groups = append(groups, map[string]any{"key": a.Key, "name": a.Title, "me": a.Name, "uid": a.MemberID, "online": s.online, "members": slices.Clone(s.members), "assistants": s.statuses()})
	}
	return map[string]any{"target": m.target, "groups": groups, "warning": m.warningLocked()}
}
func (m *Manager) ShowAssistant(key, id string) bool {
	m.mu.Lock()
	s := m.sessions[key]
	if s == nil || s.leaving || m.closed || id != "" && s.slot(id) == nil {
		m.mu.Unlock()
		return false
	}
	m.target = assistantTarget{Key: key, ID: id, Revision: m.target.Revision + 1}
	m.publish(false)
	m.mu.Unlock()
	if m.hooks.ShowAssistant != nil {
		m.hooks.ShowAssistant()
	}
	return true
}

func (m *Manager) ActiveWork() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		for _, b := range s.assistants {
			st := b.status
			if st.State == "busy" || st.State == "starting" || st.Pending != 0 || st.Queued != 0 || st.Waiting != "" {
				return true
			}
		}
	}
	return false
}

func (m *Manager) assistantCommand(op, key string, id *string, data json.RawMessage) (any, error) {
	switch op {
	case "list":
		return m.assistantList(), nil
	case "open":
		token := ""
		if id != nil {
			token = *id
		}
		if !m.ShowAssistant(key, token) {
			return nil, unavailable
		}
		return true, nil
	case "active":
		return m.ActiveWork(), nil
	}
	m.mu.Lock()
	a, s := m.account(key), m.sessions[key]
	if m.closed || s == nil || a == nil || a.Left || s.leaving || m.bindings == nil {
		m.mu.Unlock()
		return nil, unavailable
	}
	var slot *localAssistant
	if op == "new" {
		for _, b := range s.assistants {
			if !b.remembered && b.status.Name == "" && !b.status.Blocked && b.id != "" {
				slot = b
				break
			}
		}
		if slot == nil {
			slot = m.addAssistant(s, *a, protocol.NewAssistantID())
		}
		m.mu.Unlock()
		return slot.id, nil
	}
	if id != nil {
		slot = s.slot(*id)
	}
	if slot == nil {
		m.mu.Unlock()
		return nil, errors.New("请在当前群选择自己的助手。")
	}
	m.mu.Unlock()
	value, err := slot.controller.Execute(op, data)
	if op == "delete" && err == nil {
		m.mu.Lock()
		s.assistants = slices.DeleteFunc(s.assistants, func(b *localAssistant) bool { return b == slot })
		slot.cancel()
		m.publish(false)
		m.mu.Unlock()
	}
	return value, err
}
