package archive

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"tongpin.local/lan/internal/server/store"
)

var webLink = regexp.MustCompile(`(?i)(^|[^a-z0-9_+.-])https?://[\p{L}\p{N}\[]`)

func parseQuery(group string, data json.RawMessage) (query, error) {
	var q query
	if group == "" || json.Unmarshal(data, &q) != nil || q.End != 0 && q.End < q.Start {
		return query{}, store.ErrInvalid
	}
	switch q.Kind {
	case "", "all", "image", "file", "link", "bot":
	default:
		return query{}, store.ErrInvalid
	}
	q.Q, q.Filename = fold(q.Q), fold(q.Filename)
	return q, nil
}

func imageFile(f store.File) bool {
	if strings.HasPrefix(strings.ToLower(f.Type), "image/") {
		return true
	}
	switch strings.ToLower(path.Ext(f.Name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".avif", ".heic", ".heif", ".tif", ".tiff", ".svg":
		return true
	}
	return false
}

func senderUID(m store.Message) string { return m.UID() }

func (q query) sender(m store.Message) bool {
	return (q.From == "" || q.From == m.From) && (q.UID == "" || q.UID == senderUID(m))
}

func (q query) date(m store.Message) bool {
	return m.TS >= int64(q.Start) && (q.End == 0 || m.TS <= int64(q.End))
}

// A caption may match a file or image message. When matching attachment names
// and contents, apply category and filename to the same file in a mixed post.
func (q query) match(d document, details bool) ([]Match, bool) {
	m := d.message
	if q.Kind == "bot" && m.Role != "bot" || q.Kind == "link" && !webLink.MatchString(m.Text) {
		return nil, false
	}
	media := q.Kind == "file" || q.Kind == "image"
	body := q.Q == "" || strings.Contains(d.body, q.Q)
	matched := body && !media && q.Filename == ""
	matches := []Match{}
	if matched && !details {
		return nil, true
	}
	for i, f := range m.Files {
		if media && imageFile(f) != (q.Kind == "image") {
			continue
		}
		if q.Filename != "" && fold(f.Name) != q.Filename {
			continue
		}
		if q.Q == "" {
			if !details {
				return nil, true
			}
			matches = append(matches, Match{ID: f.ID, Name: f.Name, Digest: f.Digest})
			continue
		}
		a := d.files[i]
		if !details {
			if body || strings.Contains(a.name, q.Q) || strings.Contains(a.lower, q.Q) {
				return nil, true
			}
			continue
		}
		if match, ok := a.match(f, q.Q); ok || body && (media || q.Filename != "") {
			matches = append(matches, match)
		}
	}
	return matches, matched || len(matches) != 0
}

type SenderCount struct {
	Name  string `json:"name"`
	UID   string `json:"uid"`
	Role  string `json:"role"`
	Count int    `json:"count"`
}

type Facets struct {
	Senders []SenderCount `json:"senders"`
	Days    []int         `json:"days"`
	Total   int           `json:"total"`
}

// The client supplies local midnight for each day, including the first day
// of the next month. A daylight-saving transition changes the interval length.
// Older clients supply only getTimezoneOffset (UTC minus local, in minutes).
func (q query) calendar() ([]int64, error) {
	if q.Offset < -14*60 || q.Offset > 14*60 {
		return nil, store.ErrInvalid
	}
	if q.Year == 0 && q.Month == 0 && q.Midnights == nil {
		return nil, nil
	}
	if q.Year < 1 || q.Year > 9999 || q.Month < 1 || q.Month > 12 {
		return nil, store.ErrInvalid
	}
	first := time.Date(q.Year, time.Month(q.Month), 1, 0, 0, 0, 0, time.UTC)
	count := first.AddDate(0, 1, -1).Day() + 1
	bounds := q.Midnights
	if bounds == nil {
		bounds = make([]int64, count)
	} else if len(bounds) != count {
		return nil, store.ErrInvalid
	}
	for i := range bounds {
		utc := first.AddDate(0, 0, i)
		if q.Midnights == nil {
			bounds[i] = utc.Add(time.Duration(q.Offset) * time.Minute).UnixMilli()
		} else if bounds[i] < utc.Add(-14*time.Hour).UnixMilli() || bounds[i] > utc.Add(14*time.Hour).UnixMilli() ||
			i > 0 && bounds[i] <= bounds[i-1] {
			return nil, store.ErrInvalid
		}
	}
	return bounds, nil
}

// Keep alternative senders and calendar days selectable after the first
// selection. Each control applies all filters except its own.
func (idx *Index) Facets(ctx context.Context, group string, data json.RawMessage) (Facets, error) {
	q, err := parseQuery(group, data)
	if err != nil {
		return Facets{}, err
	}
	bounds, err := q.calendar()
	if err != nil {
		return Facets{}, err
	}
	q.Before = 0
	var days [32]bool
	type key struct{ uid, name, role string }
	indices := make(map[key]int)
	out := Facets{Senders: []SenderCount{}, Days: []int{}}
	err = idx.scan(ctx, group, q, func(d document) bool {
		m := d.message
		bySender, inRange := q.sender(m), q.date(m)
		if !inRange && (!bySender || q.Month == 0) {
			return false
		}
		if _, ok := q.match(d, false); !ok {
			return false
		}
		if inRange {
			uid := senderUID(m)
			k := key{uid: uid, role: m.Role}
			if uid == "" {
				k.name = m.From
			}
			i, found := indices[k]
			if !found {
				i = len(out.Senders)
				indices[k] = i
				out.Senders = append(out.Senders, SenderCount{Name: m.From, UID: uid, Role: m.Role})
			}
			out.Senders[i].Count++
			if bySender {
				out.Total++
			}
		}
		if bySender && len(bounds) > 0 {
			day := sort.Search(len(bounds), func(i int) bool { return bounds[i] > m.TS })
			if day > 0 && day < len(bounds) {
				days[day] = true
			}
		}
		return false
	})
	if err != nil {
		return Facets{}, err
	}
	for day, found := range days {
		if found {
			out.Days = append(out.Days, day)
		}
	}
	return out, nil
}
