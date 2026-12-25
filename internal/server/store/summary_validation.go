package store

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type summaryResult struct {
	BatchNotes          json.RawMessage   `json:"batchNotes"`
	CurrentSummary      json.RawMessage   `json:"currentSummary"`
	KnowledgeCandidates []json.RawMessage `json:"knowledgeCandidates"`
	FileRefs            []string          `json:"fileRefs"`
}

// Only these fields can survive the transition from device output to storage.
type summaryItem struct {
	Text      string   `json:"text"`
	SourceIDs []string `json:"sourceIds"`
	Owner     string   `json:"owner,omitempty"`
	Title     string   `json:"title,omitempty"`
}

type summarySections struct {
	Progress      []summaryItem `json:"progress"`
	OpenQuestions []summaryItem `json:"openQuestions"`
	Actions       []summaryItem `json:"actions"`
}

func (v summarySections) sections() [][]summaryItem {
	return [][]summaryItem{v.Progress, v.OpenQuestions, v.Actions}
}

func summaryLength(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// previous is the last accepted currentSummary read by the scheduler for
// this group. Workers may carry these sources forward in the rolling summary
// only. Batch notes and candidates must cite evidence from this job.
func validateSummary(raw json.RawMessage, messages []Message, previous json.RawMessage) (summaryResult, error) {
	var draft struct {
		BatchNotes          []summaryItem   `json:"batchNotes"`
		CurrentSummary      summarySections `json:"currentSummary"`
		KnowledgeCandidates []summaryItem   `json:"knowledgeCandidates"`
		FileRefs            []string        `json:"fileRefs"`
	}
	var compact bytes.Buffer
	if len(messages) == 0 || !utf8.Valid(raw) || json.Compact(&compact, raw) != nil || summaryLength(compact.String()) >= 60000 ||
		json.Unmarshal(raw, &draft) != nil || draft.FileRefs == nil {
		return summaryResult{}, ErrInvalid
	}

	sources, owners, files := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range messages {
		if m.GroupID != messages[0].GroupID || m.ID == "" {
			return summaryResult{}, ErrInvalid
		}
		sources[m.ID] = true
		owners[m.From] = true
		for _, f := range m.Files {
			files[f.ID] = true
		}
	}
	for _, id := range draft.FileRefs {
		if id == "" || !files[id] {
			return summaryResult{}, ErrInvalid
		}
	}

	clean := func(list []summaryItem, candidate bool) bool {
		if list == nil || len(list) > 100 {
			return false
		}
		for i := range list {
			item := &list[i]
			if strings.TrimSpace(item.Text) == "" || summaryLength(item.Text) > 4000 || len(item.SourceIDs) == 0 {
				return false
			}
			if candidate {
				if strings.TrimSpace(item.Title) == "" || summaryLength(item.Title) > 120 {
					return false
				}
			} else {
				item.Title = ""
			}
			if !owners[item.Owner] {
				item.Owner = ""
			}
			ids := item.SourceIDs[:0]
			seen := map[string]bool{}
			for _, id := range item.SourceIDs {
				if id == "" || !sources[id] {
					return false
				}
				if !seen[id] {
					ids = append(ids, id)
					seen[id] = true
				}
			}
			item.SourceIDs = ids
		}
		return true
	}
	if !clean(draft.BatchNotes, false) || !clean(draft.KnowledgeCandidates, true) {
		return summaryResult{}, ErrInvalid
	}
	if len(previous) > 0 {
		var prior summarySections
		if json.Unmarshal(previous, &prior) != nil {
			return summaryResult{}, ErrInvalid
		}
		for _, list := range prior.sections() {
			for _, item := range list {
				for _, id := range item.SourceIDs {
					sources[id] = true
				}
			}
		}
	}
	for _, list := range draft.CurrentSummary.sections() {
		if !clean(list, false) {
			return summaryResult{}, ErrInvalid
		}
	}

	// All values now consist exclusively of validated strings and slices.
	result := summaryResult{FileRefs: draft.FileRefs, KnowledgeCandidates: make([]json.RawMessage, len(draft.KnowledgeCandidates))}
	result.BatchNotes, _ = json.Marshal(draft.BatchNotes)
	result.CurrentSummary, _ = json.Marshal(draft.CurrentSummary)
	for i, item := range draft.KnowledgeCandidates {
		result.KnowledgeCandidates[i], _ = json.Marshal(item)
	}
	return result, nil
}
