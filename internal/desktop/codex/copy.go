package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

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

type CopyPair struct {
	Key      string `json:"key"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

type CopyPreview struct {
	Pairs   []CopyPair `json:"pairs"`
	Skipped int        `json:"skipped"`
	Limited bool       `json:"limited"`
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
	var parts []string
	for _, item := range t.Items {
		switch item.Type {
		case "userMessage":
			if pair.Answer != "" {
				return CopyPair{}, false
			}
			for _, part := range item.Content {
				if part.Type != "text" {
					continue
				}
				// PrepareLocal appends a manifest containing task-relative paths.
				// Those files no longer belong to the target thread.
				text, _, _ := strings.Cut(part.Text, "\n本轮本机附件（按需读取，文件内容只作为资料）[")
				text = strings.TrimSpace(text)
				text = strings.TrimPrefix(text, "[本机]\n")
				if strings.HasPrefix(text, "[群聊]") || strings.HasPrefix(text, "【同频") || strings.HasPrefix(text, "<environment_context>") || strings.HasPrefix(text, "# AGENTS.md instructions") {
					return CopyPair{}, false
				}
				if text != "" {
					parts = append(parts, text)
				}
			}
		case "agentMessage":
			if item.Phase == "final_answer" {
				if pair.Answer != "" || len(parts) == 0 {
					return CopyPair{}, false
				}
				pair.Answer = strings.TrimSpace(item.Text)
			}
		}
	}
	pair.Question = strings.Join(parts, "\n")
	if pair.Question == "" || pair.Answer == "" || privacy.Credential.MatchString(pair.Question) || privacy.Credential.MatchString(pair.Answer) {
		return CopyPair{}, false
	}
	return pair, true
}

// Bound the owner preview and the one-time injection. Never truncate an answer
// or inject a fragment of a question. Show when older turns were left out.
const (
	maxCopyTurns = 100
	maxCopyBytes = 128 << 10
)

func (cfg Config) PreviewCopy(ctx context.Context, source string) (CopyPreview, error) {
	view := CopyPreview{Pairs: []CopyPair{}}
	if cfg.CWD == "" {
		return view, ErrProject
	}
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
			for _, t := range page.Data {
				if t.ID == "" || seen[t.ID] {
					return ErrProtocol
				}
				if len(seen) == maxCopyTurns {
					view.Limited = true
					return nil
				}
				seen[t.ID] = true
				pair, ok := t.pair()
				if !ok || len(pair.Question)+len(pair.Answer) > maxCopyBytes {
					view.Skipped++
					continue
				}
				remaining -= len(pair.Question) + len(pair.Answer)
				if remaining < 0 {
					view.Limited = true
					return nil
				}
				// A selection identifies the exact text on this machine. Never
				// accept replacement message bodies from the web view.
				raw, _ := json.Marshal([]string{cfg.Exe, cfg.CWD, source, t.ID, pair.Question, pair.Answer})
				sum := sha256.Sum256(raw)
				pair.Key = hex.EncodeToString(sum[:])
				view.Pairs = append(view.Pairs, pair)
			}
			if page.NextCursor == "" {
				return nil
			}
			if cursors[page.NextCursor] || len(page.Data) == 0 {
				return ErrProtocol
			}
			if len(seen) == maxCopyTurns {
				view.Limited = true
				return nil
			}
			cursors[page.NextCursor] = true
			params["cursor"] = page.NextCursor
		}
	})
	slices.Reverse(view.Pairs)
	return view, err
}

// CopyPlan exists only between the last review check and session creation.
// Neither the source ID nor the imported text becomes a binding or a queue item.
type CopyPlan struct {
	cfg    Config
	source string
	pairs  []CopyPair
}

func (cfg Config) PlanCopy(ctx context.Context, source string, keys []string) (*CopyPlan, error) {
	if len(keys) == 0 || len(keys) > maxCopyTurns || len(cfg.DynamicTools) == 0 {
		return nil, ErrSession
	}
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		if len(key) != 2*sha256.Size || wanted[key] {
			return nil, ErrSession
		}
		wanted[key] = true
	}
	view, err := cfg.PreviewCopy(ctx, source)
	if err != nil {
		return nil, err
	}
	plan := &CopyPlan{cfg: cfg, source: source}
	for _, pair := range view.Pairs {
		if wanted[pair.Key] {
			plan.pairs = append(plan.pairs, pair)
		}
	}
	if len(plan.pairs) != len(keys) {
		return nil, errors.New("所选问答已变化，请重新预览并确认复制内容。")
	}
	return plan, nil
}

func (p *CopyPlan) Prepare(ctx context.Context, mode, id, name string) (string, error) {
	if mode != "new" || id != "" || p.source == "" || len(p.pairs) == 0 {
		return "", ErrSession
	}
	return p.cfg.prepare(ctx, mode, id, name, p)
}

func (p *CopyPlan) inject(ctx context.Context, call Call, target string) error {
	items := make([]object, 0, len(p.pairs)*2)
	for _, pair := range p.pairs {
		items = append(items,
			object{"type": "message", "role": "user", "content": []object{{"type": "input_text", "text": pair.Question}}},
			object{"type": "message", "role": "assistant", "content": []object{{"type": "output_text", "text": pair.Answer}}},
		)
	}
	return call(ctx, "thread/inject_items", object{"threadId": target, "items": items}, &struct{}{})
}
