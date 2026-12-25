package store

import (
	"context"
	"encoding/json"
	"errors"

	"gorm.io/gorm"
)

// Source is a hash of the old local reference, never a private invitation.
type legacyGroupRow struct {
	GroupID string `gorm:"primaryKey"`
	Source  string `gorm:"uniqueIndex;not null"`
	Payload []byte `gorm:"not null"`
}

func (s *Store) initMigration(tx *gorm.DB) error {
	var hdr schemaVersion
	if err := tx.Order("version DESC").Take(&hdr).Error; err != nil {
		return err
	}
	m := tx.Migrator()
	if hdr.Version >= 4 {
		if !m.HasTable(&legacyGroupRow{}) {
			return errors.New("missing legacy mappings")
		}
		return nil
	}
	if err := m.CreateTable(&legacyGroupRow{}); err != nil {
		return err
	}
	check := s.seal.Seal(nil, nil, []byte(s.serverID), []byte("tongpin/schema/4"))
	return tx.Create(&schemaVersion{Version: 4, KeyCheck: check}).Error
}

// LegacyMapping is the immutable baseline of an imported group. Later
// messages do not change the converted prefix or its cursor translation.
type LegacyMapping struct {
	Knowledge int64  `json:"knowledge"`
	Revisions int64  `json:"revisions"`
	Through   int64  `json:"through"`
	Key       string `json:"key"`
	ID        string `json:"id"`
	Format    string `json:"format"`
	Ended     bool   `json:"ended"`
	Messages  int64  `json:"messages"`
	Files     int64  `json:"files"`
	Bytes     int64  `json:"bytes"`
	Receipts  int64  `json:"receipts"`
	FirstID   string `json:"firstId,omitempty"`
	LastID    string `json:"lastId,omitempty"`
	Staged    int64  `json:"staged"`
	Orphans   int64  `json:"orphans"`
}

func (r legacyGroupRow) label() []byte {
	return []byte("legacy/" + r.GroupID + "/" + r.Source)
}

// VerifyHostSource checks an existing, authenticated V2 mapping. It cannot
// assign ownership or create a mapping on behalf of a connecting client.
func (s *Store) VerifyHostSource(ctx context.Context, group, source string) error {
	if !sourceKey(source) {
		return ErrForbidden
	}
	var row legacyGroupRow
	if err := s.db.WithContext(ctx).Where("group_id = ? AND source = ?", group, source).Take(&row).Error; err != nil {
		return ErrForbidden
	}
	m, err := s.mapping(row)
	if err != nil || m.Format != "host" {
		return ErrForbidden
	}
	return nil
}

func (s *Store) mapping(r legacyGroupRow) (LegacyMapping, error) {
	var m LegacyMapping
	raw, err := s.seal.Open(nil, nil, r.Payload, r.label())
	if err != nil || json.Unmarshal(raw, &m) != nil || m.ID != r.GroupID || m.Key != r.Source {
		return m, ErrInvalid
	}
	return m, nil
}

func (s *Store) legacyMappings(tx *gorm.DB) ([]LegacyMapping, error) {
	var rows []legacyGroupRow
	if err := tx.Order("group_id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]LegacyMapping, len(rows))
	for i, r := range rows {
		m, err := s.mapping(r)
		if err != nil {
			return nil, err
		}
		out[i] = m
	}
	return out, nil
}
