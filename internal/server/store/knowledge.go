package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// KnowledgeItem is the public record used by the library and the question snapshot.
// Closing an approved version does not overwrite the original review.
type KnowledgeItem struct {
	ID          string   `json:"id"`
	Topic       string   `json:"topic"`
	Title       string   `json:"title"`
	Text        string   `json:"text"`
	Projects    string   `json:"projects"`
	SourceIDs   []string `json:"sourceIds"`
	FileIDs     []string `json:"fileIds"`
	Author      string   `json:"author"`
	Status      string   `json:"status"`
	At          int64    `json:"at"`
	Version     int      `json:"version,omitempty"`
	Reviewer    string   `json:"reviewer,omitempty"`
	ReviewedAt  int64    `json:"reviewedAt,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	Replaces    string   `json:"replaces,omitempty"`
	ReplacedBy  string   `json:"replacedBy,omitempty"`
	Until       int64    `json:"until,omitempty"`
	ClosedBy    string   `json:"closedBy,omitempty"`
	CloseReason string   `json:"closeReason,omitempty"`
}

type knowledgeMaintainer struct {
	GroupID  string `gorm:"primaryKey"`
	MemberID string `gorm:"primaryKey"`
}

type knowledgeRow struct {
	Position int64  `gorm:"primaryKey"`
	GroupID  string `gorm:"not null;uniqueIndex:knowledge_by_id;uniqueIndex:knowledge_by_version"`
	ItemID   string `gorm:"not null;uniqueIndex:knowledge_by_id"`
	TopicID  string `gorm:"not null;uniqueIndex:knowledge_by_version"`
	Number   *int   `gorm:"uniqueIndex:knowledge_by_version"` // NULL until approved
	AfterSeq *int64
	UntilSeq *int64
	Payload  []byte        `gorm:"not null"`
	Item     KnowledgeItem `gorm:"-"`
}

func migrateKnowledge(tx *gorm.DB) error {
	return tx.Migrator().CreateTable(&knowledgeRow{}, &knowledgeMaintainer{})
}

func (r *knowledgeRow) label() []byte {
	b, _ := json.Marshal([]any{"knowledge", r.GroupID, r.ItemID, r.TopicID, r.Number, r.AfterSeq, r.UntilSeq})
	return b
}

func (s *Store) saveKnowledge(tx *gorm.DB, r *knowledgeRow) error {
	r.ItemID, r.TopicID = r.Item.ID, r.Item.Topic
	if r.Item.Version != 0 {
		r.Number = &r.Item.Version
	}
	payload, err := json.Marshal(r.Item)
	if err != nil {
		return err
	}
	r.Payload = s.seal.Seal(nil, nil, payload, r.label())
	if r.Position == 0 {
		return tx.Create(r).Error
	}
	return tx.Model(r).Where("group_id = ?", r.GroupID).Select("payload", "topic_id", "number", "after_seq", "until_seq").Updates(r).Error
}

// Title and source matching are performed on authenticated plaintext, without
// putting message references, search text or reviewer names in SQLite indexes.
func (s *Store) knowledgeRows(tx *gorm.DB, group string) ([]knowledgeRow, error) {
	var rows []knowledgeRow
	if err := tx.Where("group_id = ?", group).Order("position DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		r := &rows[i]
		raw, err := s.seal.Open(nil, nil, r.Payload, r.label())
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &r.Item); err != nil {
			return nil, err
		}
		r.Payload = nil
	}
	return rows, nil
}

type knowledgeQuery struct {
	CanReview   bool            `json:"canReview"`
	Maintainers []string        `json:"maintainers"`
	Items       []KnowledgeItem `json:"items"`
}

func (s *Store) knowledgeAccess(tx *gorm.DB, group, uid string) (Group, knowledgeQuery, error) {
	var out knowledgeQuery
	g, err := s.getGroup(tx, group)
	if err != nil {
		return g, out, err
	}
	if g.Ended {
		return g, out, ErrEnded
	}
	var count int64
	if err = tx.Model(&membership{}).Where("group_id = ? AND member_id = ?", group, uid).Count(&count).Error; err != nil {
		return g, out, err
	}
	if count != 1 {
		return g, out, ErrForbidden
	}
	out.Maintainers = []string{}
	if err = tx.Model(&knowledgeMaintainer{}).Where("group_id = ?", group).Order("member_id").Pluck("member_id", &out.Maintainers).Error; err != nil {
		return g, out, err
	}
	out.CanReview = g.OwnerID == uid || slices.Contains(out.Maintainers, uid)
	out.Items = []KnowledgeItem{}
	return g, out, nil
}

func knowledgeFold(text string) string {
	return strings.ToLower(norm.NFC.String(strings.TrimSpace(text)))
}

func (s *Store) SearchKnowledge(ctx context.Context, group, uid string, data json.RawMessage) (any, error) {
	var filter struct {
		History            bool
		Source, Project, Q string
	}
	if len(data) > 0 && json.Unmarshal(data, &filter) != nil {
		return nil, ErrInvalid
	}
	tx := s.db.WithContext(ctx)
	_, out, err := s.knowledgeAccess(tx, group, uid)
	if err != nil {
		return nil, err
	}
	if !filter.History {
		tx = tx.Where("number IS NOT NULL AND until_seq IS NULL")
	}
	rows, err := s.knowledgeRows(tx, group)
	if err != nil {
		return nil, err
	}
	q, project := knowledgeFold(filter.Q), knowledgeFold(filter.Project)
	for _, row := range rows {
		k := row.Item
		if filter.Source != "" && !slices.Contains(k.SourceIDs, filter.Source) {
			continue
		}
		if project != "" && k.Projects != "" && !strings.Contains(knowledgeFold(k.Projects), project) {
			continue
		}
		if q != "" && !strings.Contains(knowledgeFold(k.Title+k.Text), q) {
			continue
		}
		out.Items = append(out.Items, k)
	}
	return out, nil
}

// A decision made when the latest message is N affects questions from N+1.
// A later closure at N still leaves that version visible to question N.
func (s *Store) KnowledgeAt(ctx context.Context, group string, beforeSeq int64) ([]KnowledgeItem, error) {
	if beforeSeq < 1 {
		return nil, ErrInvalid
	}
	tx := s.db.WithContext(ctx).Where("after_seq < ? AND (until_seq IS NULL OR until_seq >= ?)", beforeSeq, beforeSeq)
	rows, err := s.knowledgeRows(tx, group)
	if err != nil {
		return nil, err
	}
	items := make([]KnowledgeItem, 0, len(rows))
	for _, row := range rows {
		k := row.Item
		k.Status = "已生效"
		k.Until, k.ClosedBy, k.CloseReason, k.ReplacedBy = 0, "", "", ""
		items = append(items, k)
	}
	return items, nil
}

func (s *Store) KnowledgeMatches(ctx context.Context, group, project, status string) (map[string]bool, error) {
	rows, err := s.knowledgeRows(s.db.WithContext(ctx), group)
	if err != nil {
		return nil, err
	}
	project = knowledgeFold(project)
	ids := make(map[string]bool)
	for _, row := range rows {
		k := row.Item
		if status != "" && status != k.Status || project != "" && !strings.Contains(knowledgeFold(k.Projects), project) {
			continue
		}
		for _, id := range k.SourceIDs {
			ids[id] = true
		}
	}
	return ids, nil
}

type knowledgeAction struct {
	Action, ID, UID, Reason, Merge, Replaces string
	Enabled                                  *bool
	SourceIDs                                []string `json:"sourceIds"`
	Title, Text, Projects                    *string
}

func uniqueSources(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	return out
}

func (d knowledgeAction) edit(k *KnowledgeItem) error {
	if d.Title != nil {
		k.Title = strings.TrimSpace(*d.Title)
	}
	if d.Text != nil {
		k.Text = strings.TrimSpace(*d.Text)
	}
	if d.Projects != nil {
		k.Projects = strings.TrimSpace(*d.Projects)
	}
	if k.Title == "" || k.Text == "" || len(utf16.Encode([]rune(k.Title))) > 120 || len(utf16.Encode([]rune(k.Text))) > 4000 || len(utf16.Encode([]rune(k.Projects))) > 180 {
		return ErrInvalid
	}
	return nil
}

func (s *Store) knowledgeSources(tx *gorm.DB, group string, k *KnowledgeItem) error {
	if len(k.SourceIDs) == 0 || len(k.SourceIDs) > 100 {
		return ErrInvalid
	}
	k.SourceIDs = uniqueSources(k.SourceIDs)
	var rows []messageRow
	if err := tx.Where("group_id = ? AND id IN ?", group, k.SourceIDs).Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) != len(k.SourceIDs) {
		return ErrInvalid
	}
	files := make(map[string][]File, len(rows))
	for _, row := range rows {
		p, err := s.decode(row)
		if err != nil {
			return err
		}
		files[row.ID] = p.Files
	}
	ids := []string{}
	for _, id := range k.SourceIDs {
		for _, f := range files[id] {
			ids = append(ids, f.ID)
		}
	}
	k.FileIDs = uniqueSources(ids)
	return nil
}

func (s *Store) proposeKnowledge(tx *gorm.DB, group, name string, d knowledgeAction, rows []knowledgeRow) (KnowledgeItem, error) {
	k := KnowledgeItem{ID: rand.Text(), Topic: rand.Text(), Author: name, Status: "待确认", At: time.Now().UnixMilli(), SourceIDs: d.SourceIDs}
	if err := d.edit(&k); err != nil {
		return k, err
	}
	if err := s.knowledgeSources(tx, group, &k); err != nil {
		return k, err
	}
	for _, row := range rows {
		old := row.Item
		if old.Status != "已生效" {
			continue
		}
		if d.Replaces == old.ID || d.Replaces == "" && old.Title == k.Title {
			k.Status, k.Topic, k.Replaces = "待核对", old.Topic, old.ID
			break
		}
	}
	if d.Replaces != "" && k.Replaces == "" {
		return k, ErrConflict
	}
	return k, s.saveKnowledge(tx, &knowledgeRow{GroupID: group, Item: k})
}

// Called inside the summary worker's lease transaction, so rejected batches
// cannot leave candidates behind. Model output may only propose.
func (s *Store) addSummaryCandidates(tx *gorm.DB, group string, candidates []json.RawMessage) error {
	if len(candidates) == 0 {
		return nil
	}
	active, err := s.knowledgeRows(tx.Where("number IS NOT NULL AND until_seq IS NULL"), group)
	if err != nil {
		return err
	}
	for _, raw := range candidates {
		var d knowledgeAction
		if json.Unmarshal(raw, &d) != nil {
			return ErrInvalid
		}
		d.Replaces = ""
		if _, err = s.proposeKnowledge(tx, group, "自动摘要", d, active); err != nil {
			return err
		}
	}
	return nil
}

func pendingKnowledge(k KnowledgeItem) bool {
	return k.Status == "待确认" || k.Status == "待核对"
}

func (s *Store) ReviewKnowledge(ctx context.Context, group, uid, name string, data json.RawMessage) (any, error) {
	var d knowledgeAction
	if json.Unmarshal(data, &d) != nil || len(utf16.Encode([]rune(d.Reason))) > 500 {
		return nil, ErrInvalid
	}
	var result any
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		g, access, err := s.knowledgeAccess(tx, group, uid)
		if err != nil {
			return err
		}
		if d.Action == "maintain" {
			result = true
			return d.updateMaintainer(tx, g, uid)
		}
		if d.Action == "revise" {
			if d.Replaces == "" {
				d.Replaces = d.ID
			}
			if d.Replaces == "" {
				return ErrInvalid
			}
			d.Action = "propose"
		}
		if d.Action == "propose" {
			active, err := s.knowledgeRows(tx.Where("number IS NOT NULL AND until_seq IS NULL"), group)
			if err != nil {
				return err
			}
			result, err = s.proposeKnowledge(tx, group, name, d, active)
			return err
		}
		if !access.CanReview {
			return ErrForbidden
		}
		if d.Action != "approve" && d.Action != "confirm" && d.Action != "retire" {
			return ErrInvalid
		}
		rows, err := s.knowledgeRows(tx, group)
		if err != nil {
			return err
		}
		var target, merge *knowledgeRow
		for i := range rows {
			if rows[i].Item.ID == d.ID {
				target = &rows[i]
			}
			if rows[i].Item.ID == d.Merge {
				merge = &rows[i]
			}
		}
		if target == nil {
			return ErrMissing
		}
		seq, err := latestSeq(tx, group)
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		if d.Action == "retire" {
			if !pendingKnowledge(target.Item) && target.Item.Status != "已生效" {
				return ErrConflict
			}
			target.close(seq, now, "已废止", "", name, d.Reason)
			result = true
			return s.saveKnowledge(tx, target)
		}
		if !pendingKnowledge(target.Item) {
			return ErrConflict
		}
		err = s.approveKnowledge(tx, d, rows, target, merge, seq, now, name)
		result = target.Item
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (d knowledgeAction) updateMaintainer(tx *gorm.DB, g Group, uid string) error {
	if g.OwnerID != uid {
		return ErrForbidden
	}
	if d.Enabled == nil || d.UID == "" || d.UID == g.OwnerID {
		return ErrInvalid
	}
	entry := knowledgeMaintainer{GroupID: g.ID, MemberID: d.UID}
	if !*d.Enabled {
		return tx.Delete(&entry).Error
	}
	var count int64
	if err := tx.Model(&membership{}).Where("group_id = ? AND member_id = ?", g.ID, d.UID).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrInvalid
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entry).Error
}

func (s *Store) approveKnowledge(tx *gorm.DB, d knowledgeAction, rows []knowledgeRow, target, merge *knowledgeRow, seq, now int64, name string) error {
	k := &target.Item
	if err := d.edit(k); err != nil {
		return err
	}
	if d.Merge != "" {
		if merge == nil || merge == target || !pendingKnowledge(merge.Item) {
			return ErrInvalid
		}
		k.SourceIDs = uniqueSources(append(k.SourceIDs, merge.Item.SourceIDs...))
		merge.close(seq, now, "已合并", k.ID, name, d.Reason)
		if err := s.saveKnowledge(tx, merge); err != nil {
			return err
		}
	}
	if err := s.knowledgeSources(tx, target.GroupID, k); err != nil {
		return err
	}
	if d.Replaces != "" {
		k.Replaces = d.Replaces
	}
	var prior *knowledgeRow
	for i := range rows {
		other := rows[i].Item
		if other.Status != "已生效" {
			continue
		}
		if other.ID == k.Replaces || other.Topic == k.Topic || other.Title == k.Title {
			if prior != nil || k.Replaces != "" && other.ID != k.Replaces {
				return ErrConflict
			}
			prior = &rows[i]
		}
	}
	if prior != nil {
		k.Topic, k.Replaces = prior.Item.Topic, prior.Item.ID
		prior.close(seq, now, "已替代", k.ID, name, d.Reason)
		if err := s.saveKnowledge(tx, prior); err != nil {
			return err
		}
	} else if k.Replaces != "" {
		return ErrConflict
	}
	version := 1
	for _, row := range rows {
		if row.Item.Topic == k.Topic {
			version = max(version, row.Item.Version+1)
		}
	}
	target.AfterSeq = &seq
	k.Version, k.Status, k.Reviewer, k.ReviewedAt, k.Reason = version, "已生效", name, now, d.Reason
	return s.saveKnowledge(tx, target)
}

func (r *knowledgeRow) close(seq, at int64, status, replacedBy, name, reason string) {
	r.UntilSeq = &seq
	r.Item.Status, r.Item.ReplacedBy, r.Item.Until = status, replacedBy, at
	r.Item.ClosedBy, r.Item.CloseReason = name, reason
}
