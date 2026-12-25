package summary

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

var errData = errors.New("摘要输入、来源或结果无效。")

type fileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type message struct {
	ID      string    `json:"id"`
	From    string    `json:"from"`
	Text    string    `json:"text"`
	TS      int64     `json:"ts"`
	ReplyTo string    `json:"replyTo,omitempty"`
	Files   []fileRef `json:"files,omitempty"`
}
type item struct {
	Text      string   `json:"text"`
	SourceIDs []string `json:"sourceIds"`
	Owner     string   `json:"owner,omitempty"`
	Title     string   `json:"title,omitempty"`
}
type sections struct {
	Progress      []item `json:"progress"`
	OpenQuestions []item `json:"openQuestions"`
	Actions       []item `json:"actions"`
}
type batch struct {
	Previous *sections `json:"previous,omitempty"`
	Messages []message `json:"messages"`
}
type result struct {
	Notes      []item   `json:"batchNotes"`
	Summary    sections `json:"currentSummary"`
	Candidates []item   `json:"knowledgeCandidates"`
	Files      []string `json:"fileRefs"`
}

func units(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

func lists(s sections) [][]item { return [][]item{s.Progress, s.OpenQuestions, s.Actions} }

// Project the claim into an allowlist. Never forward the lease, room identity,
// worker metadata, attachments or any other fields supplied by a peer.
func parseBatch(raw json.RawMessage, job offer) (batch, error) {
	var data struct {
		ID    string `json:"id"`
		Lease string `json:"lease"`
		batch
	}
	if len(raw) > 2<<20 || !utf8.Valid(raw) || json.Unmarshal(raw, &data) != nil || data.ID != job.ID || data.Lease != job.Lease || len(data.Messages) == 0 || len(data.Messages) > 100 {
		return batch{}, errData
	}
	ids := map[string]bool{}
	cost := 0
	for _, m := range data.Messages {
		n := units(m.Text)
		if m.ID == "" || len(m.ID) > 128 || ids[m.ID] || m.TS <= 0 || m.From == "" || len(m.From) > 256 || len(m.ReplyTo) > 128 || n > 4022 || cost >= 16000 || len(m.Files) > 6 {
			return batch{}, errData
		}
		cost += (n+1)/2 + 8
		ids[m.ID] = true
		for _, f := range m.Files {
			if f.ID == "" || len(f.ID) > 128 || f.Name == "" || len(f.Name) > 220 || strings.ContainsAny(f.Name, "/\\\x00") {
				return batch{}, errData
			}
		}
	}
	if data.Previous != nil {
		encoded, _ := json.Marshal(data.Previous)
		if len(encoded) > 360000 {
			return batch{}, errData
		}
		for _, list := range lists(*data.Previous) {
			if list == nil || len(list) > 100 {
				return batch{}, errData
			}
			for _, v := range list {
				if v.Title != "" || !validItem(v) {
					return batch{}, errData
				}
			}
		}
	}
	return data.batch, nil
}

func validItem(v item) bool {
	if strings.TrimSpace(v.Text) == "" || units(v.Text) > 4000 || len(v.Owner) > 256 || len(v.SourceIDs) == 0 {
		return false
	}
	for _, id := range v.SourceIDs {
		if id == "" || len(id) > 128 {
			return false
		}
	}
	return true
}

func validate(raw json.RawMessage, data batch) error {
	var r result
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var compact bytes.Buffer
	if len(raw) > 180000 || !utf8.Valid(raw) || d.Decode(&r) != nil || d.Decode(new(any)) != io.EOF || json.Compact(&compact, raw) != nil || units(compact.String()) >= 60000 || r.Files == nil {
		return errData
	}
	sources, files, owners := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range data.Messages {
		sources[m.ID] = true
		owners[m.From] = true
		for _, f := range m.Files {
			files[f.ID] = true
		}
	}
	for _, id := range r.Files {
		if !files[id] {
			return errData
		}
	}
	check := func(list []item, candidate bool) bool {
		if list == nil || len(list) > 100 {
			return false
		}
		for _, v := range list {
			if !validItem(v) || candidate != (strings.TrimSpace(v.Title) != "") || units(v.Title) > 120 || v.Owner != "" && !owners[v.Owner] {
				return false
			}
			for _, id := range v.SourceIDs {
				if !sources[id] {
					return false
				}
			}
		}
		return true
	}
	if !check(r.Notes, false) || !check(r.Candidates, true) {
		return errData
	}
	if data.Previous != nil {
		for _, list := range lists(*data.Previous) {
			for _, v := range list {
				for _, id := range v.SourceIDs {
					sources[id] = true
				}
				if v.Owner != "" {
					owners[v.Owner] = true
				}
			}
		}
	}
	for _, list := range lists(r.Summary) {
		if !check(list, false) {
			return errData
		}
	}
	return nil
}

func outputSchema() []byte {
	str := map[string]string{"type": "string"}
	array := func(items any) any { return map[string]any{"type": "array", "items": items} }
	object := func(keys []string, values ...any) any {
		fields := make(map[string]any, len(keys))
		for i, k := range keys {
			fields[k] = values[i]
		}
		return map[string]any{"type": "object", "properties": fields, "required": keys, "additionalProperties": false}
	}
	notes := array(object([]string{"text", "sourceIds"}, str, array(str)))
	actions := array(object([]string{"text", "sourceIds", "owner"}, str, array(str), str))
	candidates := array(object([]string{"text", "sourceIds", "title"}, str, array(str), str))
	current := object([]string{"progress", "openQuestions", "actions"}, notes, notes, actions)
	schema, _ := json.Marshal(object([]string{"batchNotes", "currentSummary", "knowledgeCandidates", "fileRefs"}, notes, current, candidates, array(str)))
	return schema
}
