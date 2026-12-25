// Package codex verifies App Server turns before the desktop may publish a reply.
package codex

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Call decodes the JSON-RPC result into out. Transport and RPC errors must
// propagate to the caller without resubmitting the input.
type Call func(ctx context.Context, method string, params, out any) error

type TurnRef struct {
	Queued    bool
	InputIDs  []string // Additional inputs explicitly submitted by this desktop.
	ThreadID  string
	ClientID  string
	TurnID    string // Known after turn/start. For queued input, pin the first observed ID.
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

type turn struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message        string
		CodexErrorInfo any
	} `json:"error"`
	ItemsView   string `json:"itemsView"`
	StartedAt   int64  `json:"startedAt"`
	CompletedAt int64  `json:"completedAt"`
	Items       []struct {
		Type     string `json:"type"`
		ClientID string `json:"clientId"`
		Phase    string `json:"phase"`
		Text     string `json:"text"`
	} `json:"items"`
}

// ReadTurn checks one snapshot of the input's thread. The caller controls the
// lifetime. A read never starts, queues or resumes a turn.
func ReadTurn(ctx context.Context, ref TurnRef, call Call) (Answer, error) {
	return readTurn(ctx, ref, call, nil)
}

func readTurn(ctx context.Context, ref TurnRef, call Call, hasAttachments func() bool) (Answer, error) {
	if ref.ThreadID == "" || ref.ClientID == "" {
		return Answer{}, ErrMismatch
	}
	params := map[string]any{"threadId": ref.ThreadID, "sortDirection": "desc", "itemsView": "full", "deferImages": true, "limit": 8}
	seen := map[string]bool{}
	turnIDs := map[string]bool{}
	var matched *turn
	for {
		if err := ctx.Err(); err != nil {
			return Answer{}, err
		}
		var page struct {
			Data       []turn `json:"data"`
			NextCursor string `json:"nextCursor"`
		}
		if err := call(ctx, "thread/turns/list", params, &page); err != nil {
			return Answer{}, err
		}
		if page.Data == nil {
			return Answer{}, ErrMismatch
		}
		for i, t := range page.Data {
			if t.ID == "" || turnIDs[t.ID] {
				return Answer{}, ErrMismatch
			}
			turnIDs[t.ID] = true
			if t.ItemsView != "" && t.ItemsView != "full" {
				return Answer{}, ErrUnsupported
			}
			for _, item := range t.Items {
				if item.Type != "userMessage" || item.ClientID != ref.ClientID {
					continue
				}
				if matched != nil || (ref.TurnID != "" && t.ID != ref.TurnID) {
					return Answer{}, ErrMismatch
				}
				matched = &page.Data[i]
			}
			if ref.TurnID != "" && t.ID == ref.TurnID && t.Status == "completed" && matched != &page.Data[i] {
				return Answer{}, ErrMismatch
			}
		}
		if len(page.Data) == 0 || page.NextCursor == "" {
			break
		}
		// Older pages can contain the target when Desktop started a private turn.
		oldest := page.Data[len(page.Data)-1].StartedAt
		if oldest > 0 && !ref.StartedAt.IsZero() && time.Unix(oldest, 0).Before(ref.StartedAt.Add(-time.Minute)) {
			break
		}
		if seen[page.NextCursor] {
			return Answer{}, ErrMismatch
		}
		seen[page.NextCursor] = true
		params["cursor"] = page.NextCursor
	}
	if matched != nil {
		return matched.answer(ref, hasAttachments)
	}
	return Answer{}, nil
}

func (t turn) answer(ref TurnRef, hasAttachments func() bool) (Answer, error) {
	allowed := map[string]bool{ref.ClientID: true}
	for _, id := range ref.InputIDs {
		if id == "" || allowed[id] {
			return Answer{}, ErrMismatch
		}
		allowed[id] = true
	}
	var inputs, finals int
	var text string
	for _, item := range t.Items {
		switch item.Type {
		case "userMessage":
			if !allowed[item.ClientID] {
				return Answer{}, ErrMismatch
			}
			delete(allowed, item.ClientID)
			inputs++
		case "agentMessage":
			if item.Phase == "final_answer" {
				finals++
				text = strings.TrimSpace(item.Text)
			}
		}
	}
	if inputs == 0 || (t.Status == "completed" && len(allowed) > 0) {
		return Answer{}, ErrMismatch
	}
	// Desktop can transiently report interrupted before flushing the final state.
	if t.Status == "inProgress" || (t.Status == "interrupted" && t.CompletedAt == 0) {
		return Answer{TurnID: t.ID}, nil
	}
	if t.Error != nil && accountError(t.Error.Message) {
		return Answer{}, errors.Join(ErrAccount, ErrInterrupted)
	}
	if t.Status != "completed" || t.Error != nil {
		return Answer{}, ErrInterrupted
	}
	if finals <= 1 && text == "" && hasAttachments != nil && hasAttachments() {
		return Answer{TurnID: t.ID, AttachmentsOnly: true}, nil
	}
	if finals != 1 || text == "" {
		return Answer{}, ErrFinal
	}
	return Answer{TurnID: t.ID, Text: text}, nil
}
