package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"gorm.io/gorm"
)

// A pending batch survives restart. Its reservation does not.
type summaryStateRow struct {
	GroupID    string `gorm:"primaryKey"`
	Generation int64  `gorm:"not null"`
	Payload    []byte `gorm:"not null"`
}

type summaryRevisionRow struct {
	GroupID   string `gorm:"primaryKey;uniqueIndex:summary_job"`
	Version   int64  `gorm:"primaryKey;autoIncrement:false"`
	JobID     string `gorm:"not null;uniqueIndex:summary_job"`
	Watermark int64  `gorm:"not null"`
	Payload   []byte `gorm:"not null"`
}

func migrateSummary(tx *gorm.DB) error {
	return tx.Migrator().CreateTable(&summaryStateRow{}, &summaryRevisionRow{})
}

type summaryJob struct {
	ID       string
	End      int64
	Failures int
	Error    string
}

type summaryState struct {
	generation       int64
	Version, Through int64
	Catchup          bool
	Paused           bool
	Job              *summaryJob
}

func (r summaryStateRow) label() []byte {
	return []byte("summary/state/" + r.GroupID + "/" + strconv.FormatInt(r.Generation, 10))
}

func (s *Store) readSummary(tx *gorm.DB, group string) (summaryState, error) {
	var row summaryStateRow
	err := tx.Where("group_id = ?", group).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return summaryState{}, nil
	}
	if err != nil {
		return summaryState{}, err
	}
	raw, err := s.seal.Open(nil, nil, row.Payload, row.label())
	if err != nil {
		return summaryState{}, err
	}
	state := summaryState{generation: row.Generation}
	err = json.Unmarshal(raw, &state)
	return state, err
}

func (s *Store) saveSummary(tx *gorm.DB, group string, state summaryState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	row := summaryStateRow{GroupID: group, Generation: state.generation + 1}
	row.Payload = s.seal.Seal(nil, nil, raw, row.label())
	if state.generation == 0 {
		return tx.Create(&row).Error
	}
	updated := tx.Model(&row).Where("generation = ?", state.generation).Select("generation", "payload").Updates(&row)
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected != 1 {
		return ErrConflict
	}
	return nil
}

type summaryRevision struct {
	summaryResult
	ID      string `json:"id"`
	Version int64  `json:"version"`
	At      int64  `json:"at"`
	Start   int64  `json:"start"`
	End     int64  `json:"end"`
}

// Only the revision is public. The lease and submitting account are private
// receipt data, checked even if the process has since restarted.
type summaryReceipt struct {
	Revision           summaryRevision
	UID, Lease, Device string
}

func (r summaryRevisionRow) label() []byte {
	return []byte(fmt.Sprintf("summary/revision/%s/%d/%s/%d", r.GroupID, r.Version, r.JobID, r.Watermark))
}

func (s *Store) revision(row summaryRevisionRow) (summaryReceipt, error) {
	var receipt summaryReceipt
	raw, err := s.seal.Open(nil, nil, row.Payload, row.label())
	if err != nil {
		return receipt, err
	}
	err = json.Unmarshal(raw, &receipt)
	return receipt, err
}

func (s *Store) currentRevision(tx *gorm.DB, group string, version int64) (summaryRevision, error) {
	if version == 0 {
		return summaryRevision{}, nil
	}
	var row summaryRevisionRow
	if err := tx.Where("group_id = ? AND version = ?", group, version).Take(&row).Error; err != nil {
		return summaryRevision{}, err
	}
	r, err := s.revision(row)
	return r.Revision, err
}

// SummaryAt uses the publication watermark, not the end of the batch. A
// question sent while a device was working cannot see the later result.
func (s *Store) SummaryAt(ctx context.Context, group string, beforeSeq int64) (json.RawMessage, int64, error) {
	var row summaryRevisionRow
	err := s.db.WithContext(ctx).Where("group_id = ? AND watermark < ?", group, beforeSeq).Order("version DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	r, err := s.revision(row)
	return r.Revision.CurrentSummary, r.Revision.End, err
}

func (s *Store) insertRevision(tx *gorm.DB, group string, watermark int64, receipt summaryReceipt) error {
	rev := receipt.Revision
	if watermark < rev.End {
		return ErrConflict
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	row := summaryRevisionRow{GroupID: group, JobID: rev.ID, Version: rev.Version, Watermark: watermark}
	row.Payload = s.seal.Seal(nil, nil, raw, row.label())
	return tx.Create(&row).Error
}

func (s *Store) recordSummary(tx *gorm.DB, group string, state summaryState, receipt summaryReceipt) error {
	rev := receipt.Revision
	watermark, err := latestSeq(tx, group)
	if err != nil {
		return err
	}
	if err = s.insertRevision(tx, group, watermark, receipt); err != nil {
		return err
	}
	if err = s.addSummaryCandidates(tx, group, rev.KnowledgeCandidates); err != nil {
		return err
	}
	state.Through, state.Version, state.Job = rev.End, rev.Version, nil
	return s.saveSummary(tx, group, state)
}
