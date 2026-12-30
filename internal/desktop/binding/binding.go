// Package binding stores remembered project assistants. It never starts Codex
// or publishes to a group. The owner revalidates live permissions on recovery.
package binding

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"tongpin.local/lan/internal/protocol"
	"unicode/utf16"
	"unicode/utf8"
)

type Person struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
}

// LegacyReview is local evidence, never a task or permission to send.
// Do not retain old prompts, invitations, renewal tokens or unverified turns.
type LegacyReview struct {
	Thread   string `json:"thread"`
	ReplyTo  string `json:"replyTo,omitempty"`
	ClientID string `json:"clientId,omitempty"`
	Reviewed bool   `json:"reviewed,omitempty"`
}

type Config struct {
	Import         string        `json:"import,omitempty"`
	Adapter        string        `json:"adapter,omitempty"`
	ID             string        `json:"assistantId,omitempty"`
	Disabled       bool          `json:"disabled,omitempty"`
	Model          string        `json:"model,omitempty"`
	Effort         string        `json:"effort,omitempty"`
	Reviewer       string        `json:"reviewer,omitempty"`
	Sandbox        string        `json:"sandbox,omitempty"`
	Version        string        `json:"version"`
	Name           string        `json:"name"`
	Root           string        `json:"root"`
	Exe            string        `json:"exe"`
	Thread         string        `json:"thread"`
	Source         string        `json:"source"`
	Mode           string        `json:"mode"`
	Managed        bool          `json:"managed"`
	GroupTools     bool          `json:"groupTools,omitempty"` // A managed session with the group tool set.
	Project        string        `json:"project"`
	Responsibility string        `json:"responsibility"`
	AllMembers     bool          `json:"allMembers"`
	People         []Person      `json:"people"`
	LegacyReview   *LegacyReview `json:"legacyReview,omitempty"`
}

type Fork struct {
	Source, RequestID, Thread string
	Config                    Config
}

// Only transient assistants retain bytes in memory. A remembered assistant
// stores each snapshot in protected chunks in the same transaction as the job.
type Output struct {
	Name string
	Size int
	Data []byte `json:"-"`
}

type Pending struct {
	OutputFailed                                         bool     `json:",omitempty"`
	Ready                                                bool     `json:",omitempty"`
	Outputs                                              []Output `json:",omitempty"`
	Queued                                               bool     `json:",omitempty"`
	InputIDs                                             []string `json:",omitempty"`
	Answer                                               string   `json:",omitempty"`
	Version, Kind, ThreadID, ClientID, TurnID, RequestID string
	StartedAt, Deadline                                  time.Time
	Messages, Invite                                     json.RawMessage
	Attempted                                            bool
	Files                                                []string
}

type State struct {
	Config  *Config
	Fork    *Fork
	Pending []Pending
}

var (
	ErrInvalid     = errors.New("助手绑定或待核对的任务无效")
	ErrForkPending = errors.New("上次创建助手会话的结果待核对，请勿重复创建")
	threadPattern  = regexp.MustCompile(`^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$`)
	keyPattern     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	personPattern  = regexp.MustCompile(`^[a-zA-Z0-9_-]{22,43}$`)
	filePattern    = regexp.MustCompile(`^[a-zA-Z0-9_-]{22}$`)
	namePattern    = regexp.MustCompile(`^[\pL\pN][\pL\pN._-]*$`)
	controls       = regexp.MustCompile(`[\x00-\x1f\x7f\x{202a}-\x{202e}\x{2066}-\x{2069}]`)
)

func validText(s string, limit int) bool {
	return utf8.ValidString(s) && !controls.MatchString(s) && len(utf16.Encode([]rune(s))) <= limit
}

func validName(s string) bool {
	switch strings.ToLower(s) {
	case "all", "admin", "host":
		return false
	}
	return validText(s, 20) && namePattern.MatchString(s)
}

// Validate checks the persisted shape only. Project and executable access,
// original thread ownership and online permissions are verified at activation.
func Validate(c Config) error {
	if !protocol.ValidAssistant(c.ID) || !validText(c.Model, 200) || !validText(c.Effort, 32) ||
		(c.Reviewer != "" && c.Reviewer != "user" && c.Reviewer != "auto_review") ||
		(c.Sandbox != "" && c.Sandbox != "readOnly" && c.Sandbox != "workspaceWrite") || !validName(c.Name) || !filepath.IsAbs(c.Root) || controls.MatchString(c.Root) ||
		(c.Adapter != "" && (!filepath.IsAbs(c.Adapter) || controls.MatchString(c.Adapter))) || (c.Exe != "" && (!filepath.IsAbs(c.Exe) || controls.MatchString(c.Exe))) ||
		!validText(c.Project, 32) || !validText(c.Responsibility, 512) ||
		(c.Thread != "" && !threadPattern.MatchString(c.Thread)) ||
		(c.Source != "" && (!threadPattern.MatchString(c.Source) || c.GroupTools)) ||
		(c.Mode != "" && c.Mode != "managed" && c.Mode != "fork" && c.Mode != "new") ||
		((c.Managed || c.Mode == "managed") && (c.Thread == "" || c.Thread == c.Source)) ||
		(!c.AllMembers && len(c.People) == 0) {
		return ErrInvalid
	}
	if v := c.LegacyReview; v != nil && (!threadPattern.MatchString(v.Thread) ||
		(v.ReplyTo != "" && !keyPattern.MatchString(v.ReplyTo)) ||
		(v.ClientID != "" && !keyPattern.MatchString(v.ClientID))) {
		return ErrInvalid
	}
	seen := make(map[string]bool)
	for _, p := range c.People {
		if !validName(p.Name) || !personPattern.MatchString(p.UID) || seen[p.UID] {
			return ErrInvalid
		}
		seen[p.UID] = true
	}
	return nil
}

func (p Pending) valid(c Config) bool {
	if p.Version != c.Version || p.ThreadID != c.Thread || p.ClientID == "" ||
		(p.Kind != "reply" && p.Kind != "group" && p.Kind != "local") || p.StartedAt.IsZero() || (!p.Deadline.IsZero() && !p.Deadline.After(p.StartedAt)) {
		return false
	}
	var messages []struct{ ID string }
	if json.Unmarshal(p.Messages, &messages) != nil || len(messages) == 0 || p.RequestID != protocol.ReplyID(c.ID, messages[0].ID) {
		return false
	}
	seen := make(map[string]bool)
	for _, msg := range messages {
		if msg.ID == "" || seen[msg.ID] {
			return false
		}
		seen[msg.ID] = true
	}
	if len(p.Outputs) > 6 || ((p.OutputFailed || len(p.Outputs) > 0) && (p.Kind != "reply" || p.TurnID == "")) {
		return false
	}
	remaining := 50 << 20
	for _, f := range p.Outputs {
		if f.Name == "" || f.Size < 0 || f.Size > remaining {
			return false
		}
		remaining -= f.Size
	}
	files := make(map[string]bool)
	for _, id := range p.Files {
		if !filePattern.MatchString(id) || files[id] {
			return false
		}
		files[id] = true
	}
	return true
}

func (s State) validate() error {
	if f := s.Fork; f != nil {
		if f.RequestID == "" || f.Config.Version == "" || Validate(f.Config) != nil ||
			(f.Source == "" && f.Config.Mode != "new") ||
			(f.Source != "" && !threadPattern.MatchString(f.Source)) ||
			(f.Thread != "" && (!threadPattern.MatchString(f.Thread) || f.Thread == f.Source)) ||
			len(s.Pending) > 0 {
			return ErrInvalid
		}
	}
	if s.Config == nil {
		if len(s.Pending) != 0 {
			return ErrInvalid
		}
		return nil
	}
	c := *s.Config
	if c.Version == "" || !c.Managed || c.Mode != "managed" || Validate(c) != nil {
		return ErrInvalid
	}
	clients, requests := make(map[string]bool), make(map[string]bool)
	for _, p := range s.Pending {
		if !p.valid(c) || clients[p.ClientID] || requests[p.RequestID] {
			return ErrInvalid
		}
		clients[p.ClientID], requests[p.RequestID] = true, true
	}
	return nil
}
