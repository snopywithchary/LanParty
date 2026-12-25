// Package archive queries already-authorized group history. Its in-memory
// index is disposable. Only the encrypted store owns a durable copy.
package archive

import (
	"cmp"
	"context"
	"encoding/json"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"tongpin.local/lan/internal/server/store"
)

type Match struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Digest  string `json:"digest"`
	Line    int    `json:"line,omitempty"`
	Excerpt string `json:"excerpt"`
}

type Hit struct {
	Message store.Message
	Matches []Match
}

type Index struct {
	db     *store.Store
	groups sync.Map // group ID -> *roomIndex
	budget int
}

type roomIndex struct {
	mu             sync.Mutex
	indexed, total atomic.Int64
	recent         []document // contiguous suffix of inspected messages
	bytes          int
}

type document struct {
	message store.Message
	body    string
	files   []attachment
	size    int
}

type attachment struct {
	name, text, lower string
	readable          bool
}

func New(db *store.Store) *Index { return &Index{db: db, budget: 16 << 20} }

// Progress reports messages examined, including those evicted from cache.
func (idx *Index) Progress(group string) (indexed, total int64) {
	if v, ok := idx.groups.Load(group); ok {
		r := v.(*roomIndex)
		return r.indexed.Load(), r.total.Load()
	}
	return 0, 0
}

func (idx *Index) Forget(group string) { idx.groups.Delete(group) }

// Build visits every message through the current watermark, including
// searchable attachments. Conversion uses it independently of browsing.
func (idx *Index) Build(ctx context.Context, group string) error {
	if group == "" {
		return store.ErrInvalid
	}
	v, _ := idx.groups.LoadOrStore(group, &roomIndex{})
	r := v.(*roomIndex)
	r.mu.Lock()
	defer r.mu.Unlock()
	return idx.refresh(ctx, group, r)
}

func fold(s string) string { return strings.ToLower(norm.NFC.String(strings.TrimSpace(s))) }

func searchable(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown", ".txt", ".json":
		return true
	}
	return false
}

func (idx *Index) document(ctx context.Context, m store.Message) (document, error) {
	body := fold(m.From + " " + m.Text)
	d := document{message: m, body: body, size: 512 + len(body) + len(m.Text) + len(m.Assistants)}
	for _, f := range m.Files {
		a := attachment{name: fold(f.Name)}
		if searchable(f.Name) {
			raw, err := idx.db.ReadFile(ctx, m.GroupID, m.ID, f.ID)
			if ctx.Err() != nil {
				return document{}, ctx.Err()
			}
			if err == nil && utf8.Valid(raw) {
				a.readable = true
				a.text = norm.NFC.String(string(raw))
				a.lower = strings.ToLower(a.text)
			}
		}
		d.files = append(d.files, a)
		d.size += 256 + len(f.Name) + len(a.name) + len(a.text) + len(a.lower)
	}
	return d, nil
}

func (idx *Index) refresh(ctx context.Context, group string, r *roomIndex) error {
	high, err := idx.db.LatestSeq(ctx, group)
	if err != nil {
		return err
	}
	r.total.Store(high)
	for r.indexed.Load() < high {
		rows, err := idx.db.History(ctx, group, r.indexed.Load())
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return store.ErrMissing
		}
		for _, m := range rows {
			if m.Seq > high {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			d, err := idx.document(ctx, m)
			if err != nil {
				return err
			}
			r.recent = append(r.recent, d)
			r.bytes += d.size
			for r.bytes > idx.budget {
				r.bytes -= r.recent[0].size
				r.recent[0] = document{}
				r.recent = r.recent[1:]
			}
			r.indexed.Store(m.Seq)
		}
	}
	return nil
}

// Web forms submit blank dates as empty strings and sequence numbers as
// either JSON integers or decimal strings.
type number int64

func (v *number) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" || string(raw) == `""` {
		return nil
	}
	n, err := strconv.ParseInt(strings.Trim(string(raw), `"`), 10, 64)
	if err != nil || n < 0 {
		return store.ErrInvalid
	}
	*v = number(n)
	return nil
}

type query struct {
	Q, From, Filename, Project, Status string
	Kind, UID                          string
	Before, Start, End                 number
	Year, Month, Offset                int
	Midnights                          []int64
}

// Excerpts keep original case and line numbers even when Unicode lowercase
// mapping changes the number of bytes used by a character.
func (a attachment) match(f store.File, q string) (Match, bool) {
	result := Match{ID: f.ID, Name: f.Name, Digest: f.Digest}
	if !a.readable {
		result.Excerpt = "仅有文件信息"
	}
	if q != "" {
		if pos := strings.Index(a.lower, q); pos >= 0 {
			result.Line = strings.Count(a.lower[:pos], "\n") + 1
			offset := utf8.RuneCountInString(a.lower[:pos])
			start, end, n := 0, len(a.text), 0
			for at := range a.text {
				if n == offset-60 {
					start = at
				}
				if n == offset+180 {
					end = at
					break
				}
				n++
			}
			result.Excerpt = strings.Clone(a.text[start:end])
			return result, true
		}
	}
	return result, strings.Contains(a.name, q)
}

func (idx *Index) Search(ctx context.Context, group string, data json.RawMessage) ([]Hit, error) {
	q, err := parseQuery(group, data)
	if err != nil {
		return nil, err
	}
	hits := make([]Hit, 0)
	err = idx.scan(ctx, group, q, func(d document) bool {
		m := d.message
		if !q.sender(m) || !q.date(m) {
			return false
		}
		if matches, ok := q.match(d, true); ok {
			m.Files = slices.Clone(m.Files)
			m.Assistants = slices.Clone(m.Assistants)
			hits = append(hits, Hit{Message: m, Matches: matches})
		}
		return len(hits) == 50
	})
	if err != nil {
		return nil, err
	}
	return hits, nil
}

// scan walks one group's messages newest first. Blank searches and calendar
// filters do not need an attachment index. Their first page can come directly
// from SQLite even while an unrelated keyword search rebuilds the index.
func (idx *Index) scan(ctx context.Context, group string, q query, visit func(document) bool) error {
	var knowledge map[string]bool
	filtered := q.Project != "" || q.Status != ""
	if filtered {
		var err error
		knowledge, err = idx.db.KnowledgeMatches(ctx, group, q.Project, q.Status)
		if err != nil {
			return err
		}
	}
	before := int64(q.Before)
	if q.Q != "" {
		v, _ := idx.groups.LoadOrStore(group, &roomIndex{})
		r := v.(*roomIndex)
		r.mu.Lock()
		defer r.mu.Unlock()
		if err := idx.refresh(ctx, group, r); err != nil {
			return err
		}
		if before == 0 || before > r.indexed.Load() {
			before = r.indexed.Load() + 1
		}
		// Jump straight to the previous page rather than rechecking newer hits.
		end, _ := slices.BinarySearchFunc(r.recent, before, func(d document, n int64) int {
			return cmp.Compare(d.message.Seq, n)
		})
		for _, d := range slices.Backward(r.recent[:end]) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if (!filtered || knowledge[d.message.ID]) && visit(d) {
				return nil
			}
		}
		if end > 0 {
			before = r.recent[0].message.Seq
		}
	}
	// Fall back to encrypted pages for older history evicted from the index.
	for before != 1 {
		rows, err := idx.db.Before(ctx, group, before, 50)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		before = rows[0].Seq
		for _, m := range slices.Backward(rows) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if filtered && !knowledge[m.ID] {
				continue
			}
			d := document{message: m}
			if q.Q != "" {
				d, err = idx.document(ctx, m)
				if err != nil {
					return err
				}
			}
			if visit(d) {
				return nil
			}
		}
	}
	return nil
}

func (idx *Index) Locate(ctx context.Context, group string, data json.RawMessage) ([]store.Message, error) {
	var q struct{ ID string }
	if group == "" || json.Unmarshal(data, &q) != nil || q.ID == "" {
		return nil, store.ErrInvalid
	}
	m, err := idx.db.FindMessage(ctx, group, q.ID)
	if err != nil {
		return nil, err
	}
	before, err := idx.db.Before(ctx, group, m.Seq, 10)
	if err != nil {
		return nil, err
	}
	after, err := idx.db.History(ctx, group, m.Seq)
	if err != nil {
		return nil, err
	}
	return append(append(before, m), after[:min(10, len(after))]...), nil
}
