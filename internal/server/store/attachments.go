package store

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	MaxGroupFiles = 100_000
	MaxGroupBytes = 4 << 30
)

var ErrFileQuota = errors.New("group file quota exceeded")

// Only a published message can expose a file. The name, type, digest,
// ordering and storage token stay inside the sealed payload.
type fileRow struct {
	GroupID   string `gorm:"primaryKey"`
	ID        string `gorm:"primaryKey"`
	MessageID string `gorm:"not null"`
	Size      int64  `gorm:"not null"`
	RetryOf   string `gorm:"not null"`
}

func (s *Store) initArchive(tx *gorm.DB) error {
	m := tx.Migrator()
	var hdr schemaVersion
	if err := tx.Order("version DESC").Take(&hdr).Error; err != nil {
		return err
	}
	if hdr.Version >= 3 {
		for _, model := range []any{&fileRow{}, &summaryStateRow{}, &summaryRevisionRow{}, &knowledgeRow{}, &knowledgeMaintainer{}} {
			if !m.HasTable(model) {
				return errors.New("incomplete archive schema")
			}
		}
		return nil
	}
	if err := m.CreateTable(&fileRow{}); err != nil {
		return err
	}
	if err := migrateKnowledge(tx); err != nil {
		return err
	}
	if err := migrateSummary(tx); err != nil {
		return err
	}
	// Rebuild v1/v2 attachment lookups within the schema transaction.
	var group string
	var seq int64
	for {
		var rows []messageRow
		if err := tx.Where("group_id > ? OR (group_id = ? AND seq > ?)", group, group, seq).
			Order("group_id, seq").Limit(100).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			p, err := s.decode(row)
			if err != nil {
				return err
			}
			if err = s.registerFiles(tx, p.Message, true); err != nil {
				return err
			}
			group, seq = row.GroupID, row.Seq
		}
		if len(rows) < 100 {
			break
		}
	}
	check := s.seal.Seal(nil, nil, []byte(s.serverID), []byte("tongpin/schema/3"))
	return tx.Create(&schemaVersion{Version: 3, KeyCheck: check}).Error
}

func fileUsage(tx *gorm.DB, group string) (int64, int64, error) {
	var totals struct{ N, Bytes int64 }
	err := tx.Model(&fileRow{}).Where("group_id = ? AND retry_of = ?", group, "").
		Select("COUNT(*) AS n, COALESCE(SUM(size),0) AS bytes").Scan(&totals).Error
	return totals.N, totals.Bytes, err
}

func (s *Store) Usage(ctx context.Context, group string) (int64, int64, error) {
	return fileUsage(s.db.WithContext(ctx), group)
}

func (s *Store) registerFiles(tx *gorm.DB, msg Message, historical bool) error {
	if len(msg.Files) == 0 {
		return nil
	}
	if !historical {
		n, b, err := fileUsage(tx, msg.GroupID)
		if err != nil {
			return err
		}
		for _, f := range msg.Files {
			b += int64(f.Size)
		}
		if n+int64(len(msg.Files)) > MaxGroupFiles || b > MaxGroupBytes {
			return ErrFileQuota
		}
	}
	for _, f := range msg.Files {
		var old fileRow
		err := tx.Where("group_id = ? AND id = ?", msg.GroupID, f.ID).Take(&old).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if err := tx.Create(&fileRow{GroupID: msg.GroupID, ID: f.ID, MessageID: msg.ID, Size: int64(f.Size)}).Error; err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !historical {
			return ErrConflict
		}
		// Only identical historical references may share a download ID.
		var row messageRow
		if err := tx.Where("group_id = ? AND id = ?", msg.GroupID, old.MessageID).Take(&row).Error; err != nil {
			return err
		}
		p, err := s.decode(row)
		if err != nil {
			return err
		}
		found := false
		for _, prior := range p.Files {
			if prior == f {
				found = true
				break
			}
		}
		if !found {
			return ErrConflict
		}
	}
	return nil
}

// A client may re-upload identical bytes after losing a receipt. Preserve
// those upload IDs for subsequent retries, even across a server restart.
// They never become public download IDs or count as new file versions.
func rememberUploads(tx *gorm.DB, original Message, files []File) error {
	var aliases []fileRow
	for i, f := range files {
		if f.ID != original.Files[i].ID {
			aliases = append(aliases, fileRow{GroupID: original.GroupID, ID: f.ID, MessageID: original.ID, RetryOf: original.Files[i].ID})
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&aliases).Error
}

// LoadAttachment optionally restricts replays to the original uploader.
// The caller verifies active membership before allowing a group download.
func (s *Store) LoadAttachment(ctx context.Context, group, id, owner string) (Attachment, error) {
	var row fileRow
	err := s.db.WithContext(ctx).Where("group_id = ? AND id = ?", group, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Attachment{}, ErrMissing
	}
	if err != nil {
		return Attachment{}, err
	}
	if row.RetryOf != "" {
		if owner == "" {
			return Attachment{}, ErrMissing
		}
		id = row.RetryOf
	}
	return s.attachment(ctx, group, row.MessageID, id, owner)
}
