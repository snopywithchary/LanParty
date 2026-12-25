// Package wake schedules explicitly addressed messages for one assistant.
package wake

import (
	"context"
	"errors"
	"time"
)

type Message struct {
	Operation       string `json:"operation,omitempty"`
	DiscussionID    string `json:"discussionId,omitempty"`
	DiscussionState string `json:"discussionState,omitempty"`

	RequestID    string   `json:"requestId,omitempty"`
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Cursor       string   `json:"cursor"`
	UID          string   `json:"uid"`
	Role         string   `json:"role"`
	From         string   `json:"from"`
	By           string   `json:"by,omitempty"`
	Text         string   `json:"text"`
	ReplyTo      string   `json:"replyTo,omitempty"`
	QuoteSummary string   `json:"quoteSummary,omitempty"`
	TS           int64    `json:"ts"`
	Files        []File   `json:"files,omitempty"`
	Assistants   []Member `json:"assistants,omitempty"`
}

type File struct {
	Digest string `json:"digest,omitempty"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
}

type Member struct {
	Owner          bool   `json:"owner"`
	Name           string `json:"name"`
	UID            string `json:"uid"`
	By             string `json:"by,omitempty"`
	Role           string `json:"role"`
	Project        string `json:"project,omitempty"`
	Responsibility string `json:"responsibility,omitempty"`
	Busy           bool   `json:"busy,omitempty"`
}

type Card struct {
	Name           string `json:"name"`
	Mention        string `json:"mention"`
	By             string `json:"by"`
	Project        string `json:"project"`
	Responsibility string `json:"responsibility"`
	Busy           bool   `json:"busy"`
}

type Context struct {
	Assistants    []Card `json:"assistants"`
	Self          string `json:"self"`
	Collaboration string `json:"collaboration"`
}

type Invite struct {
	Alias string `json:"alias"`
	Name  string `json:"name,omitempty"`
	UID   string `json:"uid,omitempty"`
	Error string `json:"error,omitempty"`
}

// ErrSplit is only valid before dispatching a grouped turn, for example
// when the combined attachments would exceed the supported limit.
var ErrSplit = errors.New("分组附件超限，请按单问处理")

type Blob struct {
	Message, ID string
	Data        []byte
}
type Storage interface {
	LoadQueue() ([]Message, bool, error)
	SaveQueue([]Message, bool, []Blob) error
	Handled(string) (bool, error)
}

var ErrOffline = errors.New("等待群连接")
var ErrDeferred = errors.New("等待重新投递")
var ErrHold = errors.New("等待核对状态")

type Config struct {
	Storage Storage
	Changed func(count int, paused bool)
	Policy  func() Config

	Name, UID  string
	AllMembers bool
	Allow      []string
	Members    func() []Member
	Authorized func(Message) bool
	Group      func(context.Context, []Message) ([][]string, error)
	Run        func(context.Context, []Message, *Invite) error
	Report     func(state, detail string)
	Now        func() time.Time
	Rate       *RateLimit
}
