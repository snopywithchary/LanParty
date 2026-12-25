package store

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"gorm.io/gorm"
)

// This index never contains plain file digests or group membership. Messages
// still authenticate the exact object token, filename and digest on their own.
type objectRow struct {
	Tag   string `gorm:"primaryKey"`
	Token string `gorm:"uniqueIndex;not null"`
}

func (s *Store) objectTag(digest string) string {
	h := hmac.New(sha256.New, s.objectKey)
	h.Write([]byte(digest))
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) findObject(tx *gorm.DB, tag string, f File) (string, error) {
	var row objectRow
	err := tx.Where("tag = ?", tag).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !s.checkObject(s.files, row.Token, f) {
		return "", errors.New("invalid shared attachment")
	}
	return row.Token, nil
}

func (s *Store) writeObject(data []byte) (string, error) {
	token := rand.Text()
	path := filepath.Join(s.files, token)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, err = out.Write(s.seal.Seal(nil, nil, data, []byte("file/"+token)))
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return token, nil
}

// A batch spans one send or one offline import transaction. Only files we
// created can be removed on rollback. Shared files are immutable.
type objectBatch struct {
	store  *Store
	tokens map[string]string
	fresh  map[string]string
}

func (s *Store) newBatch() *objectBatch {
	return &objectBatch{store: s, tokens: map[string]string{}, fresh: map[string]string{}}
}

func (b *objectBatch) discard() {
	for _, token := range b.fresh {
		_ = os.Remove(filepath.Join(b.store.files, token))
	}
	clear(b.fresh)
}

// Stop owning newly referenced files before COMMIT: its outcome can be
// unknown. Unpublished objects are never included in a backup.
func (b *objectBatch) keep() {
	clear(b.fresh)
	clear(b.tokens)
}

func (b *objectBatch) stage(ctx context.Context, in Input, files []File) error {
	s := b.store
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.tokens[f.Digest] != "" || b.fresh[f.Digest] != "" {
			continue
		}
		token, err := s.findObject(s.db.WithContext(ctx), s.objectTag(f.Digest), f)
		if err != nil {
			return err
		}
		if token == "" {
			token, err = s.writeObject(in.Files[i].Data)
			if err != nil {
				return err
			}
			b.fresh[f.Digest] = token
			continue
		}
		b.tokens[f.Digest] = token
	}
	return nil
}

// BEGIN IMMEDIATE serializes claims across connections. Another writer may
// already have published this content while we were preparing the ciphertext.
func (b *objectBatch) bind(tx *gorm.DB, p *payload) error {
	s := b.store
	for _, f := range p.Files {
		token := b.tokens[f.Digest]
		if token == "" {
			token = b.fresh[f.Digest]
			if token == "" {
				return ErrMissing
			}
			tag := s.objectTag(f.Digest)
			existing, err := s.findObject(tx, tag, f)
			if err != nil {
				return err
			}
			if existing == "" {
				if err = tx.Create(&objectRow{Tag: tag, Token: token}).Error; err != nil {
					return err
				}
			} else {
				if err = os.Remove(filepath.Join(s.files, token)); err != nil {
					return err
				}
				delete(b.fresh, f.Digest)
				token = existing
			}
			b.tokens[f.Digest] = token
		}
		p.Objects = append(p.Objects, token)
	}
	return nil
}
