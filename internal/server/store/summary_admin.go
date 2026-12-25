package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"

	"golang.org/x/crypto/curve25519"
	"gorm.io/gorm"
)

// AdminIssue is safe for the offline administration tool to display.
type AdminIssue struct {
	Code string `json:"code"`
}

func (e AdminIssue) Error() string { return e.Code }

// Match protocol.Box's canonical textual public key and identity hash.
func ownerID(key string) string {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(key)
	if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != key {
		return ""
	}
	if _, err = curve25519.X25519(make([]byte, 32), raw); err != nil {
		return ""
	}
	hash := sha256.Sum256([]byte(key))
	return base64.RawURLEncoding.EncodeToString(hash[:])
}

// VerifyOwner compares a public key without changing group permissions.
func (s *Store) VerifyOwner(ctx context.Context, group, public string) error {
	id := ownerID(public)
	if id == "" {
		return AdminIssue{Code: "owner_invalid"}
	}
	g, err := s.Group(ctx, group)
	if err != nil {
		return err
	}
	if g.OwnerID != id {
		return AdminIssue{Code: "owner_mismatch"}
	}
	return nil
}

// SummaryStatus does not schedule any work or return model-generated content.
func (q *Scheduler) SummaryStatus(ctx context.Context, group string) (any, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.status(q.s.db.WithContext(ctx), group, 0, false)
}

// Rebuild starts over at the first message while retaining knowledge, its
// sources, maintainers and the group's pause setting. No model runs here.
func (q *Scheduler) Rebuild(ctx context.Context, group string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	err := q.s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		g, err := q.s.getGroup(tx, group)
		if err != nil {
			return err
		}
		if g.Ended {
			return ErrEnded
		}
		old, err := q.s.readSummary(tx, group)
		if err != nil {
			return err
		}
		if err = tx.Where("group_id = ?", group).Delete(&summaryRevisionRow{}).Error; err != nil {
			return err
		}
		return q.s.saveSummary(tx, group, summaryState{generation: old.generation, Paused: old.Paused, Catchup: true})
	})
	if err == nil {
		q.release(group)
		delete(q.waiting, group)
	}
	return err
}
