package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gorm.io/gorm"
	"tongpin.local/lan/internal/protocol"
)

// The encrypted message is the only copy of the discussion text. A reply
// index supports paging without copying attachment data or scanning a group.
type discussionLink struct {
	GroupID string `gorm:"primaryKey;uniqueIndex:by_discussion_seq"`
	Root    string `gorm:"primaryKey"`
	Seq     int64  `gorm:"primaryKey;autoIncrement:false;uniqueIndex:by_discussion_seq"`
}

// A reply used to carry only its immediate parent ID. Keep the encrypted
// history and receipts intact, and derive their roots once in sequence order.
// The index and its backfill are committed in the same upgrade transaction.
func (s *Store) initDiscussions(tx *gorm.DB) error {
	m := tx.Migrator()
	fresh := !m.HasTable(&discussionLink{})
	upgrade := fresh || !m.HasIndex(&discussionLink{}, "by_discussion_seq")
	if !m.HasTable(&Discussion{}) {
		if err := m.CreateTable(&Discussion{}); err != nil {
			return err
		}
	}
	if !upgrade {
		return nil
	}
	if fresh {
		if err := m.CreateTable(&discussionLink{}); err != nil {
			return err
		}
	} else if err := m.CreateIndex(&discussionLink{}, "by_discussion_seq"); err != nil {
		return err
	}
	var groups []string
	if err := tx.Model(&messageRow{}).Distinct("group_id").Pluck("group_id", &groups).Error; err != nil {
		return err
	}
	for _, group := range groups {
		var after int64
		for {
			var page []messageRow
			if err := tx.Where("group_id=? AND seq>?", group, after).Order("seq").Limit(256).Find(&page).Error; err != nil {
				return err
			}
			for _, row := range page {
				p, err := s.decode(row)
				if err != nil {
					return err
				}
				if p.ReplyTo != "" && (fresh || p.DiscussionID == "") {
					if err = s.indexPastReply(tx, p.Message); err != nil {
						return err
					}
				}
				after = row.Seq
			}
			if len(page) < 256 {
				break
			}
		}
	}
	return nil
}

// Reads of imported and upgraded messages resolve the derived index. Raw
// decoding remains unchanged for backup fingerprints and archive verification.
func (s *Store) readMessage(tx *gorm.DB, row messageRow) (Message, error) {
	p, err := s.decode(row)
	if err != nil {
		return Message{}, err
	}
	if p.ReplyTo != "" && p.DiscussionID == "" {
		var link discussionLink
		if err = tx.Where("group_id=? AND seq=?", row.GroupID, row.Seq).Take(&link).Error; err != nil {
			return Message{}, err
		}
		p.DiscussionID = link.Root
	}
	return p.Message, nil
}

func (s *Store) replyParent(tx *gorm.DB, m Message) (Message, error) {
	var row messageRow
	if err := tx.Where("group_id=? AND id=?", m.GroupID, m.ReplyTo).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Message{}, ErrMissing
		}
		return Message{}, err
	}
	if row.Seq >= m.Seq {
		return Message{}, ErrInvalid
	}
	return s.readMessage(tx, row)
}

// Rebuilding history must not re-trigger the automatic repetition guard.
func (s *Store) indexPastReply(tx *gorm.DB, m Message) error {
	parent, err := s.replyParent(tx, m)
	if err != nil {
		return err
	}
	return tx.Create(&discussionLink{GroupID: m.GroupID, Seq: m.Seq, Root: parent.Root()}).Error
}

type Discussion struct {
	GroupID string `gorm:"primaryKey" json:"-"`
	Root    string `gorm:"primaryKey" json:"id"`
	State   string `json:"state"`
	Through int64  `json:"-"`
}

func (m Message) Root() string {
	if m.DiscussionID != "" {
		return m.DiscussionID
	}
	return m.ID
}

func discussion(tx *gorm.DB, group, root string) (Discussion, error) {
	d := Discussion{GroupID: group, Root: root}
	err := tx.Take(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		d.State = "active"
		err = nil
	}
	return d, err
}

func (s *Store) Discussion(ctx context.Context, group, root string) (Discussion, error) {
	return discussion(s.db.WithContext(ctx), group, root)
}

func (s *Store) ControlDiscussion(ctx context.Context, group, root, user, owner, state string) (Discussion, error) {
	if state != "paused" && state != "active" && state != "ended" {
		return Discussion{}, ErrInvalid
	}
	start, err := s.FindMessage(ctx, group, root)
	if err != nil {
		return Discussion{}, err
	}
	if start.Root() != root || (start.MemberID != user && user != owner) {
		return Discussion{}, ErrForbidden
	}
	var d Discussion
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e error
		d, e = discussion(tx, group, root)
		if e != nil {
			return e
		}
		if d.State == state {
			return nil
		}
		if d.State == "ended" {
			return ErrConflict
		}
		d.State = state
		d.Through, e = latestSeq(tx, group)
		if e != nil {
			return e
		}
		return tx.Save(&d).Error
	})
	return d, err
}

func (s *Store) DiscussionPage(ctx context.Context, group, root string, after int64) ([]Message, error) {
	first, err := s.FindMessage(ctx, group, root)
	if err != nil {
		return nil, err
	}
	if first.Root() != root || after < 0 {
		return nil, ErrInvalid
	}
	tx := s.db.WithContext(ctx)
	var rows []messageRow
	limit := 100
	if first.Seq > after {
		limit--
	}
	links := tx.Model(&discussionLink{}).Select("seq").Where("group_id=? AND root=? AND seq>?", group, root, after)
	err = tx.Where("group_id=? AND seq IN (?)", group, links).Order("seq").Limit(limit).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	msgs, err := s.decodeRows(tx, rows)
	if err != nil {
		return nil, err
	}
	if first.Seq > after {
		msgs = append([]Message{first}, msgs...)
	}
	return msgs, nil
}

// Check the roster copied at send time. Emails, self-mentions, humans and
// absent assistants cannot start the next automatic turn.
func invitesAssistant(m Message) bool {
	names := protocol.Mentions(m.Text)
	if len(names) == 0 {
		return false
	}
	var cards []struct{ Role, Name, UID string }
	if json.Unmarshal(m.Assistants, &cards) != nil {
		return false
	}
	for _, c := range cards {
		if c.Role == "bot" && c.UID != "" && c.UID != m.UID() && slices.Contains(names, c.Name) {
			return true
		}
	}
	return false
}

// Only automatic handoffs can trigger the repetition guard. Human replies
// and an explicit resume break the sequence, regardless of the total count.
func (s *Store) linkDiscussion(tx *gorm.DB, m *Message) error {
	if m.ReplyTo == "" {
		return nil
	}
	parent, err := s.replyParent(tx, *m)
	if err != nil {
		return err
	}
	m.DiscussionID = parent.Root()
	d, err := discussion(tx, m.GroupID, m.DiscussionID)
	if err != nil {
		return err
	}
	if d.State == "active" && m.Role == "bot" && parent.Role == "bot" && invitesAssistant(*m) {
		// Look back through the most recent invitation from each side.
		var prev []messageRow
		links := tx.Model(&discussionLink{}).Select("seq").Where("group_id=? AND root=? AND seq>?", m.GroupID, d.Root, d.Through)
		if err = tx.Where("group_id=? AND seq IN (?)", m.GroupID, links).Order("seq DESC").Limit(100).Find(&prev).Error; err != nil {
			return err
		}
		for _, p := range prev {
			a, e := s.decode(p)
			if e != nil {
				return e
			}
			if a.Role != "bot" {
				break
			}
			if a.UID() != m.UID() {
				continue
			}
			if strings.Join(strings.Fields(a.Text), " ") == strings.Join(strings.Fields(m.Text), " ") && invitesAssistant(a.Message) {
				d.State = "paused"
				d.Through = m.Seq
				if err = tx.Save(&d).Error; err != nil {
					return err
				}
			}
			break
		}
	}
	if d.State != "active" {
		m.DiscussionState = d.State
	}
	return tx.Create(&discussionLink{GroupID: m.GroupID, Root: m.DiscussionID, Seq: m.Seq}).Error
}
