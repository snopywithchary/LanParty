package archive

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"tongpin.local/lan/internal/server/store"
)

// Compact exposes the same public message fields as the desktop history.
func Compact(m store.Message) map[string]any {
	uid := m.UID()
	out := map[string]any{
		"id": m.ID, "cursor": strconv.FormatInt(m.Seq, 10), "ts": m.TS, "from": m.From,
		"discussionId": m.Root(), "discussionState": m.DiscussionState, "kind": "message", "role": m.Role, "uid": uid, "text": m.Text, "replyTo": m.ReplyTo,
	}
	if m.By != "" {
		out["by"] = m.By
	}
	if m.RequestID != "" {
		out["requestId"] = m.RequestID
	}
	if len(m.Files) > 0 {
		out["files"] = m.Files
	}
	if len(m.Assistants) > 0 {
		out["assistants"] = m.Assistants
	}
	return out
}

var termPattern = regexp.MustCompile(`[a-z0-9_.-]{2,}|[\p{Han}]{2,}`)

func questionTerms(question string) []string {
	var words []string
	for _, term := range termPattern.FindAllString(question, -1) {
		r, _ := utf8.DecodeRuneInString(term)
		if unicode.Is(unicode.Han, r) {
			runes := []rune(term)
			for i := 1; i < len(runes) && len(words) < 32; i++ {
				w := string(runes[i-1 : i+1])
				if !slices.Contains(words, w) {
					words = append(words, w)
				}
			}
		} else if !slices.Contains(words, term) {
			words = append(words, term)
		}
		if len(words) == 32 {
			break
		}
	}
	return words
}

// Count UTF-16 units as in the desktop client, keeping surrogate pairs intact.
func clipText(text string, limit int, remaining *int) string {
	limit = min(limit, max(60, *remaining))
	for i, r := range text {
		size := utf16.RuneLen(r)
		if size > limit {
			return text[:i]
		}
		limit -= size
		*remaining -= size
	}
	return text
}

// Filenames may touch Chinese words but must not match old-spec.md or spec.md.bak.
func refersTo(question, name string) bool {
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	word := func(c byte) bool { return alnum(c) || c == '_' || c == '-' }
	for start := 0; name != "" && start < len(question); {
		at := strings.Index(question[start:], name)
		if at < 0 {
			return false
		}
		at += start
		start = at + 1
		if at > 0 && (word(question[at-1]) || question[at-1] == '.') {
			continue
		}
		tail := question[at+len(name):]
		if len(tail) > 0 && word(tail[0]) || len(tail) > 1 && tail[0] == '.' && alnum(tail[1]) {
			continue
		}
		return true
	}
	return false
}

type fileHit struct {
	from string
	ts   int64
	file store.File
}

func groupFiles(hits []fileHit) ([]map[string]any, [][]map[string]any) {
	slices.Reverse(hits)
	names := map[string][]fileHit{}
	var order []string
	for _, h := range hits {
		key := fold(h.file.Name)
		versions := names[key]
		if len(versions) == 0 {
			order = append(order, key)
		}
		if i := slices.IndexFunc(versions, func(v fileHit) bool { return v.file.ID == h.file.ID }); i >= 0 {
			versions[i] = h
		} else {
			versions = append(versions, h)
			names[key] = versions[max(0, len(versions)-20):]
		}
	}
	matches := []map[string]any{}
	ambiguous := [][]map[string]any{}
	for _, key := range order {
		versions := names[key]
		if len(versions) == 1 {
			h := versions[0]
			matches = append(matches, map[string]any{"from": h.from, "ts": h.ts, "files": []store.File{h.file}})
			continue
		}
		var choices []map[string]any
		for _, h := range versions {
			choices = append(choices, map[string]any{"from": h.from, "ts": h.ts, "name": h.file.Name})
		}
		ambiguous = append(ambiguous, choices)
	}
	return matches, ambiguous
}

// Context reconstructs the group's view at the question's sequence. Later
// messages and decisions must stay invisible even when timestamps coincide.
func Context(ctx context.Context, db *store.Store, group, id string) (any, error) {
	q, err := db.FindMessage(ctx, group, id)
	if err != nil {
		return nil, err
	}
	items, err := db.KnowledgeAt(ctx, group, q.Seq)
	if err != nil {
		return nil, err
	}
	summary, through, err := db.SummaryAt(ctx, group, q.Seq)
	if err != nil {
		return nil, err
	}
	question := fold(q.Text)
	words := questionTerms(question)
	score := func(text string) int {
		text = fold(text)
		n := 0
		for _, w := range words {
			if strings.Contains(text, w) {
				n++
			}
		}
		return n
	}
	slices.SortStableFunc(items, func(a, b store.KnowledgeItem) int { return score(b.Title+b.Text) - score(a.Title+a.Text) })
	remaining := 24000
	sources := map[string]bool{}
	knowledge := []map[string]any{}
	for _, k := range items[:min(8, len(items))] {
		for _, source := range k.SourceIDs {
			sources[source] = true
		}
		knowledge = append(knowledge, map[string]any{"title": k.Title, "text": clipText(k.Text, 4000, &remaining), "version": k.Version, "projects": k.Projects, "sources": k.SourceIDs})
	}
	out := map[string]any{"next": nil}
	if len(q.Assistants) > 0 {
		out["assistants"] = q.Assistants
	}
	excluded := map[string]bool{}
	for _, f := range q.Files {
		excluded[fold(f.Name)] = true
	}
	if q.ReplyTo != "" {
		quote, err := db.FindMessage(ctx, group, q.ReplyTo)
		if err != nil {
			return nil, err
		}
		if quote.Seq < q.Seq {
			out["quote"] = Compact(quote)
			for _, f := range quote.Files {
				excluded[fold(f.Name)] = true
			}
		}
	}

	// Page backward so the database never returns a message at or after q.
	var recent, cited, related, discussion []store.Message
	var hits []fileHit
	total, uncovered := 0, 0
	for before := q.Seq; before > 1; {
		page, err := db.Before(ctx, group, before, 100)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		before = page[0].Seq
		for _, m := range slices.Backward(page) {
			total++
			if q.Root() == m.Root() && (len(discussion) < 100 || m.ID == q.Root()) {
				discussion = append(discussion, m)
			}
			if m.Seq > through {
				uncovered++
			}
			if len(recent) < 30 {
				recent = append(recent, m)
			}
			if sources[m.ID] {
				if len(cited) < 15 {
					cited = append(cited, m)
				}
			} else if len(related) < 15 && score(m.Text) > 0 {
				related = append(related, m)
			}
			for _, f := range slices.Backward(m.Files) {
				key := fold(f.Name)
				if !excluded[key] && refersTo(question, key) {
					hits = append(hits, fileHit{m.From, m.TS, f})
				}
			}
		}
	}
	thread := []map[string]any{}
	for _, m := range slices.Backward(discussion) {
		thread = append(thread, map[string]any{"id": m.ID, "from": m.From, "ts": m.TS, "text": clipText(m.Text, 1000, &remaining)})
	}
	evidence := []map[string]any{}
	for _, m := range append(cited, related...) {
		if len(evidence) == 15 {
			break
		}
		evidence = append(evidence, map[string]any{"id": m.ID, "from": m.From, "ts": m.TS, "text": clipText(m.Text, 500, &remaining)})
	}
	messages := make([]map[string]any, len(recent))
	for i, m := range recent {
		m.Text = clipText(m.Text, 800, &remaining)
		messages[len(recent)-1-i] = Compact(m)
	}
	out["messages"] = messages
	if total > 30 {
		out["next"] = messages[0]["cursor"]
	}
	matches, ambiguous := groupFiles(hits)
	out["matches"] = matches
	reference := map[string]any{
		"discussion": thread, "knowledge": knowledge, "evidence": evidence, "uncovered": max(0, uncovered-30), "ambiguous": ambiguous,
		"guidance": "同名文件不明确时列出时间、发送者请成员选择。分别说明现行知识和冲突提议，标注版本及消息出处。",
	}
	if remaining > 0 && len(summary) > 0 {
		reference["summary"] = summary
	}
	out["reference"] = reference
	return out, nil
}
