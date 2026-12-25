package task

import (
	"regexp"
	"slices"
	"strings"

	"tongpin.local/lan/internal/desktop/wake"
)

// Decode only the reference fields used by the group prompt. General history,
// keyword evidence and the room summary stay out of model input.
type references struct {
	Discussion []wake.Message
	Knowledge  []knowledge
	Ambiguous  [][]fileChoice
}

type fileChoice struct {
	Name string `json:"name"`
	From string `json:"from"`
	TS   int64  `json:"ts"`
}

type knowledge struct {
	Title    string   `json:"title"`
	Text     string   `json:"text"`
	Version  int      `json:"version"`
	Projects []string `json:"projects,omitempty"`
	Sources  []string `json:"sources,omitempty"`
}

// The server ranks entries but can also return entries with zero matches.
// An explicit citation or a shared term beyond the assistant mention is needed.
var topicWord = regexp.MustCompile(`[a-z0-9][a-z0-9_.-]+|[\p{Han}]{2,}`)

func topics(text string) []string {
	for _, name := range wake.Mentions(text) {
		text = strings.ReplaceAll(text, "@"+name, "")
	}
	var terms []string
	for _, word := range topicWord.FindAllString(fold(text), -1) {
		if word[0] < 128 {
			terms = append(terms, word)
			continue
		}
		r := []rune(word)
		for i := 1; i < len(r); i++ {
			terms = append(terms, string(r[i-1:i+1]))
		}
	}
	return terms
}

func (k knowledge) matches(terms []string, m wake.Message) bool {
	if m.ReplyTo != "" && slices.Contains(k.Sources, m.ReplyTo) || m.DiscussionID != "" && slices.Contains(k.Sources, m.DiscussionID) {
		return true
	}
	topic := fold(k.Title + " " + strings.Join(k.Projects, " ") + " " + k.Text)
	return slices.ContainsFunc(terms, func(term string) bool { return strings.Contains(topic, term) })
}

type groupPrompt struct {
	Questions []map[string]any          `json:"questions"`
	Messages  map[string]map[string]any `json:"messages,omitempty"`
	Knowledge []knowledge               `json:"knowledge,omitempty"`
	asked     map[string]bool
}

// Each question keeps its own references and upper cursor. The body of each
// message appears once in the whole batch, even when it is also a question.
func (p *groupPrompt) add(t *Task, question map[string]any, m wake.Message, h history) {
	p.Questions = append(p.Questions, question)
	if q := h.Quote; q != nil {
		question["quote"] = q.ID
		if !p.asked[q.ID] {
			// A direct quote supersedes a clipped excerpt of the same message.
			body := t.visible(*q)
			delete(body, "id")
			p.Messages[q.ID] = body
		}
	}
	rows := h.Reference.Discussion // ordered from discussion root to newest
	var ids []string
	for i, row := range rows {
		if i != 0 && i < len(rows)-2 {
			continue
		}
		if row.Cursor != "" && (number(row.Cursor) == 0 || number(row.Cursor) >= number(m.Cursor)) {
			continue
		}
		if row.ID == "" || row.ID == m.ID || row.ID == m.ReplyTo || slices.Contains(ids, row.ID) {
			continue
		}
		ids = append(ids, row.ID)
		if !p.asked[row.ID] && p.Messages[row.ID] == nil {
			p.Messages[row.ID] = map[string]any{"from": row.From, "ts": row.TS, "text": row.Text}
			t.references[row.ID] = m.Cursor
		}
	}
	if len(ids) > 0 {
		question["discussion"] = ids
	}
	if len(h.Reference.Ambiguous) > 0 {
		for _, choices := range h.Reference.Ambiguous {
			for i := range choices {
				choices[i].Name = displayName(choices[i].Name)
			}
		}
		question["ambiguous"] = h.Reference.Ambiguous
	}
	if len(h.Reference.Knowledge) == 0 {
		return
	}
	terms := topics(m.Text)
	var indexes []int
	for _, item := range h.Reference.Knowledge {
		if !item.matches(terms, m) {
			continue
		}
		index := slices.IndexFunc(p.Knowledge, func(other knowledge) bool {
			return other.Title == item.Title && other.Version == item.Version && other.Text == item.Text &&
				slices.Equal(other.Sources, item.Sources) && slices.Equal(other.Projects, item.Projects)
		})
		if index == -1 {
			index = len(p.Knowledge)
			p.Knowledge = append(p.Knowledge, item)
		}
		for _, id := range item.Sources {
			t.references[id] = m.Cursor
		}
		if !slices.Contains(indexes, index) {
			indexes = append(indexes, index)
		}
		if len(indexes) == 2 {
			break
		}
	}
	if len(indexes) > 0 {
		question["knowledgeIndexes"] = indexes
	}
}
