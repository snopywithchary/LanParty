package store

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrForbidden = errors.New("group owner required")
	ErrEnded     = errors.New("group has ended")
)

type Group struct {
	ID, Title, OwnerID string
	Ended              bool
}

type groupRow struct {
	ID      string `gorm:"primaryKey"`
	OwnerID string `gorm:"not null"`
	Title   []byte `gorm:"not null"`
	Ended   bool   `gorm:"not null"`
}

type membership struct {
	GroupID  string   `gorm:"primaryKey"`
	MemberID string   `gorm:"primaryKey"`
	Name     []byte   `gorm:"not null"`
	Group    groupRow `gorm:"foreignKey:GroupID;references:ID"`
}

// NormalizeName matches the desktop before presence checks and storage.
func NormalizeName(name string) string {
	return norm.NFC.String(strings.TrimSpace(name))
}

// Keep the SDK's addressing rules and count UTF-16 units like the shared UI.
func ValidName(name string) bool {
	name = NormalizeName(name)
	switch strings.ToLower(name) {
	case "", "admin", "host", "all":
		return false
	}
	var script *unicode.RangeTable
	units := 0
	for i, r := range name {
		units += utf16.RuneLen(r)
		if units > 20 {
			return false
		}
		if i > 0 && (r == '.' || r == '-' || r == '_') {
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			return false
		}
		for _, alphabet := range []*unicode.RangeTable{unicode.Latin, unicode.Cyrillic, unicode.Greek} {
			if unicode.In(r, alphabet) {
				if script != nil && script != alphabet {
					return false
				}
				script = alphabet
				break
			}
		}
	}
	return true
}

func groupLabel(id, owner string, ended bool) []byte {
	return []byte("group/" + id + "/" + owner + "/" + strconv.FormatBool(ended))
}

func (s *Store) saveName(tx *gorm.DB, id, memberID, name string) error {
	label := []byte("member/" + id + "/" + memberID)
	m := membership{GroupID: id, MemberID: memberID, Name: s.seal.Seal(nil, nil, []byte(NormalizeName(name)), label)}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "group_id"}, {Name: "member_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"name"}),
	}).Create(&m).Error
}

func newGroupID(tx *gorm.DB) (string, error) {
	for {
		n, err := rand.Int(rand.Reader, big.NewInt(9_000_000_000))
		if err != nil {
			return "", err
		}
		id := strconv.FormatInt(1_000_000_000+n.Int64(), 10)
		var count int64
		if err = tx.Model(&groupRow{}).Where("id = ?", id).Count(&count).Error; err != nil {
			return "", err
		}
		if count != 0 {
			continue
		}
		// Pre-v2 messages may already use a group number without an owner record.
		if err = tx.Model(&messageRow{}).Where("group_id = ?", id).Count(&count).Error; err != nil {
			return "", err
		}
		if count == 0 {
			return id, nil
		}
	}
}

func (s *Store) CreateGroup(ctx context.Context, title, memberID, name string) (Group, error) {
	title = strings.TrimSpace(title)
	if memberID == "" || !ValidName(name) || title == "" || !utf8.ValidString(title) || len(utf16.Encode([]rune(title))) > 36 {
		return Group{}, ErrInvalid
	}
	var g Group
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		id, err := newGroupID(tx)
		if err != nil {
			return err
		}
		g = Group{ID: id, Title: title, OwnerID: memberID}
		row := groupRow{ID: id, OwnerID: memberID, Title: s.seal.Seal(nil, nil, []byte(title), groupLabel(id, memberID, false))}
		if err = tx.Create(&row).Error; err != nil {
			return err
		}
		return s.saveName(tx, id, memberID, name)
	})
	if err != nil {
		return Group{}, err
	}
	return g, nil
}

func (s *Store) getGroup(tx *gorm.DB, id string) (Group, error) {
	var row groupRow
	err := tx.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Group{}, ErrMissing
	}
	if err != nil {
		return Group{}, err
	}
	title, err := s.seal.Open(nil, nil, row.Title, groupLabel(id, row.OwnerID, row.Ended))
	if err != nil {
		return Group{}, err
	}
	return Group{ID: id, Title: string(title), OwnerID: row.OwnerID, Ended: row.Ended}, nil
}

// Group returns ended groups for local inspection. They cannot be joined.
func (s *Store) Group(ctx context.Context, id string) (Group, error) {
	return s.getGroup(s.db.WithContext(ctx), id)
}

// The transport enforces online name uniqueness and capacity. Offline
// memberships are keyed by authenticated identity, never by display name.
func (s *Store) JoinGroup(ctx context.Context, id, memberID, name string) (Group, error) {
	if memberID == "" || !ValidName(name) {
		return Group{}, ErrInvalid
	}
	var g Group
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		g, err = s.getGroup(tx, id)
		if err != nil {
			return err
		}
		if g.Ended {
			return ErrEnded
		}
		return s.saveName(tx, id, memberID, name)
	})
	if err != nil {
		return Group{}, err
	}
	return g, nil
}

func (s *Store) EndGroup(ctx context.Context, id, memberID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		g, err := s.getGroup(tx, id)
		if err != nil {
			return err
		}
		if g.OwnerID != memberID {
			return ErrForbidden
		}
		if g.Ended {
			return ErrEnded
		}
		title := s.seal.Seal(nil, nil, []byte(g.Title), groupLabel(id, memberID, true))
		return tx.Model(&groupRow{}).Where("id = ?", id).Updates(groupRow{Ended: true, Title: title}).Error
	})
}
