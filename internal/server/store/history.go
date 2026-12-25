package store

import (
	"context"
	"errors"
	"slices"

	"gorm.io/gorm"
)

func latestSeq(tx *gorm.DB, group string) (int64, error) {
	var seq int64
	err := tx.Model(&messageRow{}).Where("group_id = ?", group).Select("COALESCE(MAX(seq), 0)").Scan(&seq).Error
	return seq, err
}

// LatestSeq returns the group's high-water mark, or zero for an empty group.
func (s *Store) LatestSeq(ctx context.Context, group string) (int64, error) {
	return latestSeq(s.db.WithContext(ctx), group)
}

func (s *Store) decodeRows(tx *gorm.DB, rows []messageRow) ([]Message, error) {
	messages := make([]Message, 0, len(rows))
	for _, row := range rows {
		m, err := s.readMessage(tx, row)
		if err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, nil
}

// Before returns the nearest older messages in chronological order.
// Use zero to start at the latest page, then the first sequence of each page.
func (s *Store) Before(ctx context.Context, group string, before int64, limit int) ([]Message, error) {
	if before < 0 || limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	query := s.db.WithContext(ctx).Where("group_id = ?", group)
	if before > 0 {
		query = query.Where("seq < ?", before)
	}
	var rows []messageRow
	if err := query.Order("seq DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	return s.decodeRows(s.db.WithContext(ctx), rows)
}

func (s *Store) FindMessage(ctx context.Context, group, id string) (Message, error) {
	var row messageRow
	err := s.db.WithContext(ctx).Where("group_id = ? AND id = ?", group, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Message{}, ErrMissing
	}
	if err != nil {
		return Message{}, err
	}
	return s.readMessage(s.db.WithContext(ctx), row)
}
