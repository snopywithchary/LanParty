package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"gorm.io/gorm"
)

// V4 used a new random storage token for every logical attachment. Preserve
// the first verified ciphertext and change only the encrypted storage pointers.
// Message IDs, public attachment metadata and receipt fingerprints stay stable.
func (s *Store) initObjects(tx *gorm.DB, snapshot bool) error {
	var hdr schemaVersion
	if err := tx.Order("version DESC").Take(&hdr).Error; err != nil {
		return err
	}
	if hdr.Version == 5 {
		if !tx.Migrator().HasTable(&objectRow{}) {
			return errors.New("missing attachment object index")
		}
		return nil
	}
	if snapshot {
		s.legacyObjects = true
		return nil
	}
	if err := tx.Migrator().CreateTable(&objectRow{}); err != nil {
		return err
	}
	var retired []string
	var group string
	var seq int64
	seen := map[string]bool{}
	for {
		var rows []messageRow
		if err := tx.Where("group_id > ? OR (group_id = ? AND seq > ?)", group, group, seq).Order("group_id, seq").Limit(100).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			p, err := s.decode(row)
			if err != nil || len(p.Files) != len(p.Objects) {
				return errors.New("invalid legacy attachment references")
			}
			group, seq = row.GroupID, row.Seq
			changed := false
			for i, f := range p.Files {
				token := p.Objects[i]
				if seen[token] || !s.checkObject(s.files, token, f) {
					return errors.New("damaged legacy attachment")
				}
				seen[token] = true
				tag := s.objectTag(f.Digest)
				var existing objectRow
				err := tx.Where("tag = ?", tag).Take(&existing).Error
				if errors.Is(err, gorm.ErrRecordNotFound) {
					if err = tx.Create(&objectRow{Tag: tag, Token: token}).Error; err != nil {
						return err
					}
					continue
				}
				if err != nil {
					return err
				}
				p.Objects[i] = existing.Token
				retired = append(retired, token)
				changed = true
			}
			if changed {
				raw, err := json.Marshal(p)
				if err != nil {
					return err
				}
				sealed := s.seal.Seal(nil, nil, raw, row.label())
				result := tx.Model(&row).Update("payload", sealed)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return errors.New("attachment migration lost a message")
				}
			}
		}
		if len(rows) < 100 {
			break
		}
	}
	if len(retired) > 0 {
		raw, err := json.Marshal(retired)
		if err != nil {
			return err
		}
		if err := tx.Migrator().CreateTable(&objectCleanup{}); err != nil {
			return err
		}
		sealed := s.seal.Seal(nil, nil, raw, s.cleanupLabel())
		if err := tx.Create(&objectCleanup{ID: 1, Tokens: sealed}).Error; err != nil {
			return err
		}
	}
	check := s.seal.Seal(nil, nil, []byte(s.serverID), []byte("tongpin/schema/5"))
	return tx.Create(&schemaVersion{Version: 5, KeyCheck: check}).Error
}

// This one-off manifest commits with the new references. A crash between
// unlinking files and dropping the table simply replays the same list.
type objectCleanup struct {
	ID     int    `gorm:"primaryKey;autoIncrement:false"`
	Tokens []byte `gorm:"not null"`
}

func (s *Store) cleanupLabel() []byte {
	return []byte("tongpin/retired/v5/" + s.serverID)
}

func (s *Store) cleanRetiredObjects() error {
	if !s.db.Migrator().HasTable(&objectCleanup{}) {
		return nil
	}
	var pending objectCleanup
	if err := s.db.Take(&pending, 1).Error; err != nil {
		return err
	}
	raw, err := s.seal.Open(nil, nil, pending.Tokens, s.cleanupLabel())
	if err != nil {
		return err
	}
	var tokens []string
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return err
	}
	for _, token := range tokens {
		var n int64
		if err := s.db.Model(&objectRow{}).Where("token = ?", token).Count(&n).Error; err != nil {
			return err
		}
		if !objectName.MatchString(token) || n != 0 {
			return errors.New("invalid retired attachment")
		}
		path := filepath.Join(s.files, token)
		st, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return errors.New("unexpected retired attachment type")
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return s.db.Migrator().DropTable(&objectCleanup{})
}
