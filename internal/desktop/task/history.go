package task

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"tongpin.local/lan/internal/desktop/wake"
)

const (
	getMessages   = "get_group_messages"
	searchHistory = "search_group_history"
	getDiscussion = "get_discussion"
)

// historyTools describes only group reads. Neither the group nor the identity
// used to read it is selectable by the caller.
func historyTools() []map[string]any {
	type obj = map[string]any
	spec := func(name, description string) obj {
		fields := obj{
			"source": obj{"type": "string", "description": "本轮 questions 中对应提问的 source。只有一个问题时可省略。"},
			"cursor": obj{"type": "string", "description": "继续读取时传上页 nextCursor。"},
			"limit":  obj{"type": "integer", "minimum": 1, "maximum": 100, "description": "本次最多返回的消息数，默认 30。"},
		}
		required := []string{}
		if name == searchHistory {
			fields["query"] = obj{"type": "string", "description": "非空搜索关键词。"}
			required = append(required, "query")
		}
		return obj{"type": "function", "name": name, "description": description, "deferLoading": false,
			"inputSchema": obj{"type": "object", "properties": fields, "required": required, "additionalProperties": false}}
	}
	return []obj{
		spec(getMessages, "读取本群提问前的消息，每页按时间正序。省略 cursor 从提问前开始，传 earlierCursor 可跳过已提供的近期消息。向前翻页。"),
		spec(searchHistory, "在本群提问前的可见历史中按关键词搜索，最新匹配在前。向前翻页。"),
		spec(getDiscussion, "从讨论起点正序读取当前问题所属讨论，直至该问题。若有 nextCursor 则继续向后读取。"),
	}
}

type historyArgs struct {
	Source, Cursor, Query string
	Limit                 *int
}

type historyResult struct {
	Next     string           `json:"nextCursor,omitempty"`
	Messages []map[string]any `json:"messages"`
}

// readHistory resolves the source against the actual submitted questions. A
// cursor can narrow this snapshot, never select a different room or a newer
// point in time. Insertions and grouped questions have independent snapshots.
func (t *Task) readHistory(ctx context.Context, batch []wake.Message, tool string, raw json.RawMessage) (json.RawMessage, error) {
	var args historyArgs
	if !decodeArgs(raw, &args) {
		return nil, errHistory
	}
	limit := 30
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > 100 || len(batch) == 0 || (args.Source == "" && len(batch) != 1) {
		return nil, errHistory
	}
	i := slices.IndexFunc(batch, func(m wake.Message) bool { return args.Source == "" || m.Cursor == args.Source })
	if i < 0 || batch[i].Role == "local" || batch[i].ID == "" {
		return nil, errHistory
	}
	m := batch[i]
	ceiling, cursor := number(m.Cursor), number(args.Cursor)
	if ceiling == 0 || (args.Cursor != "" && (cursor == 0 || cursor >= ceiling)) || (tool != searchHistory && args.Query != "") {
		return nil, errHistory
	}

	var page struct {
		ID, Next string
		Messages []wake.Message
	}
	before := m.Cursor
	if cursor != 0 {
		before = args.Cursor
	}
	var more bool
	var root string
	switch tool {
	case getMessages:
		if err := invoke(ctx, t.call, "poll", map[string]any{"before": before, "limit": limit}, &page); err != nil {
			return nil, err
		}
		// Take the newest rows first when clipping, then restore chronological order.
		slices.Reverse(page.Messages)
		more = page.Next != ""
	case searchHistory:
		query := strings.TrimSpace(args.Query)
		if query == "" {
			return nil, errHistory
		}
		if err := invoke(ctx, t.call, "history.search", map[string]any{"q": query, "before": before}, &page.Messages); err != nil {
			return nil, err
		}
		more = len(page.Messages) == 50
	case getDiscussion:
		root = m.DiscussionID
		if root == "" {
			root = m.ID
		}
		if err := invoke(ctx, t.call, "discussion.get", map[string]any{"id": m.ID, "since": args.Cursor}, &page); err != nil {
			return nil, err
		}
		if page.ID != root {
			return nil, errHistory
		}
		more = page.Next != ""
	default:
		return nil, errHistory
	}
	if page.Messages == nil {
		return nil, errHistory
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Bound the model input without losing the remainder of a server page.
	// Advance only through rows actually returned to the model.
	out := historyResult{Messages: []map[string]any{}}
	last := number(before)
	if tool == getDiscussion {
		last = cursor
	}
	var next string
	budget := 16 << 10
	for _, item := range page.Messages {
		seq := number(item.Cursor)
		if tool == getDiscussion {
			if seq > ceiling {
				more = false
				break
			}
			if seq <= last || item.DiscussionID != root {
				return nil, errHistory
			}
		} else if seq == 0 || seq >= last {
			continue
		}
		if len(out.Messages) >= limit {
			more = true
			break
		}
		// Estimate the whole public row before granting access to its files.
		data, err := json.Marshal(item)
		if err != nil {
			return nil, errHistory
		}
		if len(out.Messages) > 0 && len(data) > budget {
			more = true
			break
		}
		budget -= len(data)
		out.Messages = append(out.Messages, t.visible(item))
		next, last = item.Cursor, seq
	}
	if more && last != ceiling {
		out.Next = next
	}
	if tool == getMessages {
		slices.Reverse(out.Messages)
	}
	return json.Marshal(out)
}
