package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"gorm.io/gorm"
)

func (a *groupCheck) checkSummary(tx *gorm.DB, s *Store) error {
	state, err := s.readSummary(tx, a.ID)
	if err != nil {
		return errors.New("invalid summary state")
	}
	var previous json.RawMessage
	var watermark int64
	for {
		var rows []summaryRevisionRow
		query := tx.Where("group_id = ?", a.ID)
		if a.Revisions != 0 {
			query = query.Where("version > ?", a.Revisions)
		}
		if query.Order("version").Limit(16).Find(&rows).Error != nil {
			return errors.New("cannot read revisions")
		}
		for _, row := range rows {
			r, err := s.revision(row)
			v := r.Revision
			if state.Job != nil && state.Job.ID == row.JobID {
				return errors.New("pending job already has a revision")
			}
			if err != nil || v.ID == "" || v.ID != row.JobID || row.Version != a.Revisions+1 || v.Version != row.Version ||
				v.Start != a.Through || v.End <= v.Start || v.At <= 0 || row.Watermark < v.End || row.Watermark < watermark || row.Watermark > a.Messages {
				return errors.New("invalid summary revision or watermark")
			}
			if r.UID != "" || r.Device != "" || r.Lease != "" {
				if !a.members[r.UID] || !summaryDeviceID.MatchString(r.Device) || r.Lease == "" || v.End-v.Start > summaryBatch {
					return errors.New("invalid summary receipt")
				}
			} else if v.End > a.legacy.Messages {
				return errors.New("missing summary receipt")
			}
			messages, err := s.summaryRange(tx, a.ID, v.Start, v.End)
			if err != nil || int64(len(messages)) != v.End-v.Start {
				return errors.New("invalid summary batch")
			}
			raw, err := json.Marshal(v.summaryResult)
			if err != nil {
				return errors.New("invalid summary content")
			}
			// Stored JSON may have escaped '<' as six characters. Enforce the
			// original worker limit on the unescaped representation.
			if len(raw) >= 60000 {
				var plain any
				var b bytes.Buffer
				enc := json.NewEncoder(&b)
				enc.SetEscapeHTML(false)
				if json.Unmarshal(raw, &plain) != nil || enc.Encode(plain) != nil {
					return errors.New("invalid summary content")
				}
				raw = b.Bytes()
			}
			if _, err = validateSummary(raw, messages, previous); err != nil {
				return errors.New("invalid summary sources")
			}
			a.hash.Encode(r)
			a.hash.Encode(row.Watermark)
			previous = v.CurrentSummary
			watermark = row.Watermark
			a.Through = v.End
			a.Revisions++
		}
		if len(rows) < 16 {
			break
		}
	}
	if state.Through != a.Through || state.Version != a.Revisions {
		return errors.New("summary progress mismatch")
	}
	if job := state.Job; job != nil {
		if job.ID == "" || job.End <= state.Through || job.End > a.Messages || job.End-state.Through > summaryBatch || job.Failures < 0 || job.Failures > 3 {
			return errors.New("invalid pending summary job")
		}
	}
	a.Pending = a.Messages - a.Through
	return a.hash.Encode(state)
}

func validKnowledgeLinks(k KnowledgeItem, byID map[string]*KnowledgeItem) bool {
	if k.Topic == "" || k.Version < 0 || k.At <= 0 || k.Until < 0 || k.ReviewedAt < 0 {
		return false
	}
	if k.Replaces != "" {
		prev := byID[k.Replaces]
		if prev == nil || prev.Topic != k.Topic || prev.Version <= 0 {
			return false
		}
		if k.Version > 0 && (prev.Version+1 != k.Version || prev.ReplacedBy != k.ID) {
			return false
		}
	}
	if k.ReplacedBy != "" {
		next := byID[k.ReplacedBy]
		if next == nil || next.ID == k.ID || next.Version <= 0 {
			return false
		}
		if k.Status != "已合并" && (next.Topic != k.Topic || next.Replaces != k.ID) {
			return false
		}
	}
	switch k.Status {
	case "待确认", "待核对":
		return k.Version == 0 && k.Until == 0 && k.ReplacedBy == ""
	case "已合并":
		return k.Version == 0 && k.ReplacedBy != ""
	case "已生效":
		return k.Version > 0 && k.Until == 0 && k.ReplacedBy == ""
	case "已替代":
		return k.Version > 0 && k.Until > 0 && k.ReplacedBy != ""
	case "已废止":
		return k.Until > 0 && k.ReplacedBy == ""
	case "来源待核对":
		return true
	}
	return false
}

func (a *groupCheck) checkKnowledge(tx *gorm.DB, s *Store) error {
	rows, err := s.knowledgeRows(tx, a.ID)
	if err != nil {
		return errors.New("invalid knowledge records")
	}
	items := make(map[string]*KnowledgeItem, len(rows))
	active := make(map[string]bool)
	for i := range rows {
		items[rows[i].ItemID] = &rows[i].Item
	}
	for _, r := range rows {
		k := r.Item
		if k.ID == "" || k.Topic == "" || k.ID != r.ItemID || k.Topic != r.TopicID || k.Version < 0 ||
			(k.Version == 0) != (r.Number == nil) || r.Number != nil && *r.Number != k.Version || (r.AfterSeq != nil) != (r.Number != nil) {
			return errors.New("invalid knowledge version")
		}
		if !validKnowledgeLinks(k, items) || (knowledgeAction{}).edit(&k) != nil || k.Status == "已生效" && active[k.Topic] {
			return errors.New("invalid knowledge reference")
		}
		if k.Status == "已生效" {
			active[k.Topic] = true
		}
		derived := k
		if s.knowledgeSources(tx, a.ID, &derived) != nil || !slices.Equal(derived.SourceIDs, k.SourceIDs) || !slices.Equal(derived.FileIDs, k.FileIDs) {
			return errors.New("invalid knowledge sources")
		}
		var seq int64
		for _, id := range k.SourceIDs {
			seq = max(seq, a.seq[id])
		}
		if r.AfterSeq != nil {
			if *r.AfterSeq < seq || *r.AfterSeq > a.Messages {
				return errors.New("invalid knowledge publication position")
			}
			seq = *r.AfterSeq
		}
		if r.UntilSeq != nil && (*r.UntilSeq < seq || *r.UntilSeq > a.Messages) {
			return errors.New("invalid knowledge end position")
		}
		if (k.Status == "已生效") != (r.Number != nil && r.UntilSeq == nil) {
			return errors.New("invalid knowledge status")
		}
		a.hash.Encode(k)
		a.hash.Encode(r.AfterSeq)
		a.hash.Encode(r.UntilSeq)
		a.Knowledge++
	}
	return nil
}
