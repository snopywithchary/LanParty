package codex

import (
	"errors"
	"time"
)

type TurnRef struct {
	Queued    bool
	InputIDs  []string // Additional inputs explicitly submitted by this desktop.
	ThreadID  string
	ClientID  string
	TurnID    string // Local identifier saved before submission.
	StartedAt time.Time
}

type Answer struct {
	TurnID          string
	Text            string
	AttachmentsOnly bool // Completed and matched, with a locally validated output.
}

var (
	ErrMismatch    = errors.New("检测到插话或轮次归属不明，已拦截本次群回复")
	ErrInterrupted = errors.New("助手任务中断或失败")
	ErrFinal       = errors.New("无法确认唯一的最终答复")
)
