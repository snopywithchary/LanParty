package codex

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"tongpin.local/lan/internal/desktop/privacy"
)

type Model struct {
	Model         string   `json:"model"`
	Name          string   `json:"name"`
	Default       bool     `json:"default"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"defaultEffort"`
}
type HistoryPage struct {
	Entries []Event `json:"entries"`
	Next    string  `json:"next"`
}
type Sources struct {
	Threads []Thread `json:"data"`
	Next    string   `json:"nextCursor"`
}
type airMeta struct {
	Jetbrains struct {
		Air struct {
			Phase            string
			Archived         bool
			Capabilities     []string
			ReasoningEfforts struct {
				Values      []string
				Recommended string
			}
		}
	}
}
type sessionInfo struct {
	SessionID, Title, CWD string
	Meta                  airMeta `json:"_meta"`
}
type sessionList struct {
	Sessions   []sessionInfo
	NextCursor string
}

func (cfg Config) withACP(ctx context.Context, fn func(*acpSession, *connection) error) error {
	a := &acpSession{cfg: cfg}
	c, err := a.open(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(a, c)
}
func (cfg Config) Models(ctx context.Context) ([]Model, error) {
	var models []Model
	err := cfg.withACP(ctx, func(a *acpSession, c *connection) error {
		if a.caps.AgentCapabilities.SessionCapabilities.Options == nil {
			return ErrACPCapability
		}
		var data struct {
			ConfigOptions []struct {
				ID, CurrentValue string
				Options          []struct {
					Value, Name string
					Meta        airMeta `json:"_meta"`
				}
			}
		}
		if err := c.call(ctx, "session/options", object{"cwd": cfg.CWD}, &data); err != nil {
			return err
		}
		var current string
		var efforts []string
		for _, opt := range data.ConfigOptions {
			switch opt.ID {
			case "model":
				for _, v := range opt.Options {
					if v.Value == "" {
						continue
					}
					e := v.Meta.Jetbrains.Air.ReasoningEfforts
					models = append(models, Model{Model: v.Value, Name: v.Name, Default: v.Value == opt.CurrentValue, Efforts: e.Values, DefaultEffort: e.Recommended})
				}
			case "reasoning_effort":
				current = opt.CurrentValue
				for _, v := range opt.Options {
					efforts = append(efforts, v.Value)
				}
			}
		}
		for i, m := range models {
			if m.Name == "" {
				models[i].Name = m.Model
			}
			if len(m.Efforts) == 0 {
				models[i].Efforts = []string{}
				if m.Default {
					models[i].Efforts = efforts
					models[i].DefaultEffort = current
				}
			}
		}
		if len(models) == 0 {
			return ErrACPCapability
		}
		return nil
	})
	return models, err
}
func (a *acpSession) list(ctx context.Context, c *connection, cursor string) (sessionList, error) {
	var page sessionList
	if a.caps.AgentCapabilities.SessionCapabilities.List == nil {
		return page, ErrACPCapability
	}
	params := object{}
	if a.cfg.CWD != "" {
		params["cwd"] = a.cfg.CWD
	}
	if cursor != "" {
		params["cursor"] = cursor
	}
	if err := c.call(ctx, "session/list", params, &page); err != nil {
		return page, err
	}
	if page.Sessions == nil || cursor != "" && page.NextCursor == cursor {
		return page, ErrProtocol
	}
	return page, nil
}
func (cfg Config) Sources(ctx context.Context, cursor string) (Sources, error) {
	out := Sources{Threads: []Thread{}}
	err := cfg.withACP(ctx, func(a *acpSession, c *connection) error {
		page, err := a.list(ctx, c, cursor)
		if err != nil {
			return err
		}
		for _, row := range page.Sessions {
			if row.SessionID == "" || row.Meta.Jetbrains.Air.Archived || !sameProject(row.CWD, cfg.CWD) {
				continue
			}
			if privacy.Credential.MatchString(row.Title) {
				row.Title = ""
			}
			out.Threads = append(out.Threads, Thread{ID: row.SessionID, Name: row.Title, CWD: row.CWD})
		}
		out.Next = page.NextCursor
		return nil
	})
	return out, err
}
func (a *acpSession) indexed(ctx context.Context, c *connection, id string) (Thread, error) {
	if id == "" {
		return Thread{}, ErrSession
	}
	seen := map[string]bool{}
	cursor := ""
	for !seen[cursor] {
		seen[cursor] = true
		var page sessionList
		var err error
		if slices.Contains(a.caps.Meta.Jetbrains.Air.Capabilities, "sessionBatchGet") {
			err = c.call(ctx, "_session/batch_get", object{"sessionIds": []string{id}}, &page)
		} else {
			page, err = a.list(ctx, c, cursor)
		}
		if err != nil {
			return Thread{}, err
		}
		for _, v := range page.Sessions {
			if v.SessionID != id {
				continue
			}
			if v.Meta.Jetbrains.Air.Archived {
				return Thread{}, ErrArchived
			}
			if !sameProject(v.CWD, a.cfg.CWD) {
				return Thread{}, ErrProject
			}
			return Thread{ID: id, CWD: v.CWD}, nil
		}
		cursor = page.NextCursor
		if cursor == "" {
			return Thread{}, ErrSession
		}
	}
	return Thread{}, ErrProtocol
}

// Empty sessions are absent from the adapter's index. Only a known local
// binding may use this fallback, and only if the read contains no messages.
func (a *acpSession) inspect(ctx context.Context, c *connection, id string) (Thread, error) {
	row, err := a.indexed(ctx, c, id)
	if err != ErrSession || id == "" || id != a.cfg.ManagedID || a.cfg.CWD == "" || !a.caps.Meta.SessionRead.Supported {
		return row, err
	}
	empty := &transcript{id: id}
	a.mu.Lock()
	saved := a.replay
	a.replay = empty
	a.mu.Unlock()
	err = c.call(ctx, "_session/read", object{"sessionId": id, "cwd": a.cfg.CWD}, &struct{}{})
	a.mu.Lock()
	a.replay = saved
	a.mu.Unlock()
	if err != nil {
		return Thread{}, err
	}
	empty.mu.Lock()
	defer empty.mu.Unlock()
	if empty.invalid || len(empty.messages) > 0 {
		return Thread{}, ErrSession
	}
	return Thread{ID: id, CWD: a.cfg.CWD}, nil
}

func (cfg Config) Inspect(ctx context.Context, id string) (out Thread, err error) {
	err = cfg.withACP(ctx, func(a *acpSession, c *connection) error { var e error; out, e = a.inspect(ctx, c, id); return e })
	return
}

// Only a dedicated read connection collects replay messages. Never dispatch
// approvals or tools while replaying a historical session.
type transcript struct {
	mu       sync.Mutex
	id       string
	messages []record
	size     int
	invalid  bool
}
type record struct{ Kind, ID, Phase, Text string }

func (t *transcript) receive(f frame) bool {
	if f.Method != "session/update" || validRequestID(f.ID) {
		return false
	}
	var v struct {
		SessionID string
		Update    struct {
			SessionUpdate, MessageID string
			Meta                     airMeta `json:"_meta"`
			Content                  json.RawMessage
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if json.Unmarshal(f.Params, &v) != nil {
		t.invalid = true
		return true
	}
	if v.SessionID != t.id {
		return true
	}
	u := v.Update
	var kind string
	switch u.SessionUpdate {
	case "user_message_chunk":
		kind = "user"
	case "agent_message_chunk":
		kind = "answer"
	default:
		return true
	}
	var block struct{ Type, Text string }
	if json.Unmarshal(u.Content, &block) != nil || block.Type != "text" {
		return true
	}
	t.size += len(block.Text)
	if t.size > 32<<20 || len(t.messages) > 50000 {
		t.invalid = true
		return true
	}
	phase := u.Meta.Jetbrains.Air.Phase
	if n := len(t.messages); n > 0 && u.MessageID != "" {
		last := &t.messages[n-1]
		if last.ID == u.MessageID && last.Kind == kind {
			last.Text += block.Text
			if phase != "" {
				last.Phase = phase
			}
			return true
		}
	}
	t.messages = append(t.messages, record{kind, u.MessageID, phase, block.Text})
	return true
}
func (cfg Config) read(ctx context.Context, id string) ([]record, error) {
	t := &transcript{id: id}
	a := &acpSession{cfg: cfg, replay: t}
	c, err := a.open(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if _, err = a.inspect(ctx, c, id); err != nil {
		return nil, err
	}
	if !a.caps.Meta.SessionRead.Supported {
		return nil, ErrACPCapability
	}
	if err = c.call(ctx, "_session/read", object{"sessionId": id, "cwd": cfg.CWD}, &struct{}{}); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.invalid {
		return nil, ErrProtocol
	}
	return slices.Clone(t.messages), nil
}
func visibleText(s string) string {
	if strings.HasPrefix(s, "[同频输入 ") {
		if _, tail, ok := strings.Cut(s, "]\n"); ok {
			return tail
		}
	}
	return s
}
func (cfg Config) History(ctx context.Context, id, cursor string) (HistoryPage, error) {
	out := HistoryPage{Entries: []Event{}}
	list, err := cfg.read(ctx, id)
	if err != nil {
		return out, err
	}
	end := len(list)
	if cursor != "" {
		n, e := strconv.Atoi(cursor)
		if e != nil || n < 1 || n > end {
			return out, ErrProtocol
		}
		end = n
	}
	start := max(0, end-100)
	for _, m := range list[start:end] {
		if m.Phase == "commentary" {
			continue
		}
		value := m.Text
		if m.Kind == "user" {
			value, _, _ = strings.Cut(visibleText(m.Text), ImportHeader)
		}
		out.Entries = append(out.Entries, Event{Kind: m.Kind, ID: m.ID, Text: clipped(value)})
	}
	if start > 0 {
		out.Next = strconv.Itoa(start)
	}
	return out, nil
}
