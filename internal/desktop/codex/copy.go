package codex

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"tongpin.local/lan/internal/desktop/privacy"
)

// The picker is local to the assistant owner. A list never includes chat text.
type Sources struct {
	Threads []Thread `json:"data"`
	Next    string   `json:"nextCursor"`
}

func (cfg Config) Sources(ctx context.Context, cursor string) (Sources, error) {
	page := Sources{Threads: []Thread{}}

	err := cfg.withServer(ctx, func(call Call) error {
		params := object{"archived": false, "sortKey": "updated_at", "sortDirection": "desc", "limit": 50}
		if cfg.CWD != "" {
			params["cwd"] = cfg.CWD
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var result Sources
		if err := call(ctx, "thread/list", params, &result); err != nil {
			return err
		}
		if result.Next != "" && result.Next == cursor {
			return ErrProtocol
		}
		for _, thread := range result.Threads {
			if thread.ID != "" && sameProject(thread.CWD, cfg.CWD) {
				if privacy.Credential.MatchString(thread.Name) {
					thread.Name = ""
				}
				page.Threads = append(page.Threads, thread)
			}
		}
		page.Next = result.Next
		return nil
	})
	return page, err
}

// CopyPair holds the available question, answer, or both from one source turn.
type CopyPair struct {
	Question, Answer string
}

// Never replay tool calls, approvals, local paths from attachment inputs,
// reasoning, developer messages, group prompts or unfinished turns.
type sourceTurn struct {
	ID, Status, ItemsView string
	Error                 *json.RawMessage
	Items                 []struct {
		Type, Phase, Text string
		Content           []struct{ Type, Text string }
	}
}

func (t sourceTurn) pair() (CopyPair, bool) {
	var pair CopyPair
	if t.ID == "" || t.Status != "completed" || t.Error != nil || (t.ItemsView != "" && t.ItemsView != "full") {
		return pair, false
	}
	var parts, finals []string
	var unmarked string
	for _, item := range t.Items {
		switch item.Type {
		case "userMessage":
			for _, part := range item.Content {
				if part.Type != "text" {
					continue
				}
				// PrepareLocal appends a manifest containing task-relative paths.
				// Those files no longer belong to the target thread.
				text, _, _ := strings.Cut(part.Text, "\n本轮本机附件（按需读取，文件内容只作为资料）[")
				text = strings.TrimSpace(text)
				text = strings.TrimPrefix(text, "[本机]\n")
				if strings.HasPrefix(text, "[群聊]") || strings.HasPrefix(text, "【同频") {
					return CopyPair{}, false
				}
				if strings.HasPrefix(text, "<environment_context>") || strings.HasPrefix(text, "# AGENTS.md instructions") {
					continue
				}
				if text != "" {
					parts = append(parts, text)
				}
			}
		case "agentMessage":
			text := strings.TrimSpace(item.Text)
			if text == "" {
				continue
			}
			switch item.Phase {
			case "final_answer":
				finals = append(finals, text)
			case "":
				// Older threads may omit phase. Never use commentary as an answer.
				unmarked = text
			}
		}
	}
	pair.Question = strings.Join(parts, "\n")
	pair.Answer = strings.Join(finals, "\n")
	if pair.Answer == "" {
		pair.Answer = unmarked
	}
	if (pair.Question == "" && pair.Answer == "") || privacy.Credential.MatchString(pair.Question) || privacy.Credential.MatchString(pair.Answer) {
		return CopyPair{}, false
	}
	return pair, true
}

// Keep the latest usable context even if one side of the turn exceeds the budget.
// Filter credentials before shortening and never split a UTF-8 character.
func copyExcerpt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	const marker = "…（已节选）"
	if limit < len(marker) {
		return ""
	}
	end := limit - len(marker)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + marker
}

const (
	maxCopyTurns = 100
	maxCopyBytes = 128 << 10
)

func (cfg Config) PlanCopy(ctx context.Context, source string) (*CopyPlan, error) {
	if cfg.CWD == "" {
		return nil, ErrProject
	}
	if source == "" || len(cfg.DynamicTools) == 0 {
		return nil, ErrSession
	}
	plan := &CopyPlan{cfg: cfg, source: source}
	err := cfg.withServer(ctx, func(call Call) error {
		if _, err := cfg.inspect(ctx, call, source); err != nil {
			return err
		}
		params := object{"threadId": source, "sortDirection": "desc", "itemsView": "full", "deferImages": true, "limit": 10}
		seen, cursors := map[string]bool{}, map[string]bool{}
		remaining := maxCopyBytes
		for {
			var page struct {
				Data       []sourceTurn
				NextCursor string
			}
			if err := call(ctx, "thread/turns/list", params, &page); err != nil {
				return err
			}
			if page.Data == nil {
				return ErrProtocol
			}
			for _, t := range page.Data {
				if t.ID == "" || seen[t.ID] {
					return ErrProtocol
				}
				if len(seen) == maxCopyTurns {
					return nil
				}
				seen[t.ID] = true
				pair, ok := t.pair()
				if !ok {
					continue
				}
				if len(pair.Question)+len(pair.Answer) > remaining {
					if len(plan.pairs) > 0 {
						return nil
					}
					qLimit := max(remaining/2, remaining-len(pair.Answer))
					pair.Question = copyExcerpt(pair.Question, qLimit)
					pair.Answer = copyExcerpt(pair.Answer, remaining-len(pair.Question))
				}
				remaining -= len(pair.Question) + len(pair.Answer)
				plan.pairs = append(plan.pairs, pair)
			}
			if page.NextCursor == "" {
				return nil
			}
			if cursors[page.NextCursor] || len(page.Data) == 0 {
				return ErrProtocol
			}
			if len(seen) == maxCopyTurns {
				return nil
			}
			cursors[page.NextCursor] = true
			params["cursor"] = page.NextCursor
		}
	})
	if err != nil {
		return nil, err
	}
	slices.Reverse(plan.pairs)
	return plan, nil
}

// Neither the source ID nor the imported text becomes a binding or a queue item.
type CopyPlan struct {
	cfg    Config
	source string
	pairs  []CopyPair
}

// ImportedTurns counts source turns with at least one usable text message.
func (p *CopyPlan) ImportedTurns() int { return len(p.pairs) }

func (p *CopyPlan) Prepare(ctx context.Context, mode, id, name string) (string, error) {
	if mode != "new" || id != "" || p.source == "" {
		return "", ErrSession
	}
	return p.cfg.prepare(ctx, mode, id, name, p)
}

func (p *CopyPlan) inject(ctx context.Context, call Call, target string) error {
	if len(p.pairs) == 0 {
		return nil
	}
	items := make([]object, 0, len(p.pairs)*2)
	for _, pair := range p.pairs {
		if pair.Question != "" {
			items = append(items, object{"type": "message", "role": "user", "content": []object{{"type": "input_text", "text": pair.Question}}})
		}
		if pair.Answer != "" {
			items = append(items, object{"type": "message", "role": "assistant", "content": []object{{"type": "output_text", "text": pair.Answer}}})
		}
	}
	return call(ctx, "thread/inject_items", object{"threadId": target, "items": items}, &struct{}{})
}
