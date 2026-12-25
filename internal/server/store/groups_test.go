package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestGroupIdentityAndEnd(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	var serverID string
	var original Group
	t.Run("create", func(t *testing.T) {
		s := openTest(t, dir)
		serverID = s.ServerID()
		if serverID == "" {
			t.Fatal("missing server ID")
		}
		var err error
		original, err = s.CreateGroup(ctx, " 现场联调 ", "owner", "张工")
		if err != nil || !regexp.MustCompile("^[1-9][0-9]{9}$").MatchString(original.ID) || original.Title != "现场联调" || original.OwnerID != "owner" || original.Ended {
			t.Fatal(original, err)
		}
		in := sample()
		in.GroupID = original.ID
		if _, err = s.Send(ctx, in); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("rejoin", func(t *testing.T) {
		s := openTest(t, dir)
		if s.ServerID() != serverID {
			t.Fatal("server ID changed")
		}
		id := original.ID
		for _, name := range []string{"张工", "张工", "新名字"} {
			g, err := s.JoinGroup(ctx, id, "peer", name)
			if err != nil || g != original {
				t.Fatal(g, err)
			}
		}
		var row groupRow
		if err := s.db.Where("id = ?", id).Take(&row).Error; err != nil || bytes.Contains(row.Title, []byte(original.Title)) {
			t.Fatal("group title exposed", err)
		}
		var members []membership
		if err := s.db.Where("group_id = ?", id).Find(&members).Error; err != nil || len(members) != 2 {
			t.Fatal("membership idempotence", err)
		}
		for _, m := range members {
			expected := map[string]string{"owner": "张工", "peer": "新名字"}[m.MemberID]
			label := []byte("member/" + id + "/" + m.MemberID)
			name, err := s.seal.Open(nil, nil, m.Name, label)
			if err != nil || string(name) != expected || bytes.Contains(m.Name, name) {
				t.Fatal("member name mismatch", err)
			}
		}
		if err := s.EndGroup(ctx, id, "peer"); !errors.Is(err, ErrForbidden) {
			t.Fatal(err)
		}
		if err := s.EndGroup(ctx, id, "owner"); err != nil {
			t.Fatal(err)
		}
	})
	s := openTest(t, dir)
	g, err := s.Group(ctx, original.ID)
	if err != nil || !g.Ended || g.OwnerID != original.OwnerID || s.ServerID() != serverID {
		t.Fatal(g, err)
	}
	if _, err = s.JoinGroup(ctx, g.ID, "owner", "另一个名字"); !errors.Is(err, ErrEnded) {
		t.Fatal(err)
	}
	if err = s.EndGroup(ctx, g.ID, "owner"); !errors.Is(err, ErrEnded) {
		t.Fatal(err)
	}
	history, err := s.History(ctx, g.ID, 0)
	if err != nil || len(history) != 1 {
		t.Fatal("missing retained history", err)
	}
	other, err := s.CreateGroup(ctx, g.Title, "peer", "张工")
	if err != nil || other.ID == g.ID || other.OwnerID != "peer" {
		t.Fatal(other, err)
	}
	if _, err = s.Group(ctx, "missing"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	if _, err = s.JoinGroup(ctx, "missing", "guest", "新成员"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
}

func TestGroupNameRules(t *testing.T) {
	for _, name := range []string{"甲", "a.b_c-d", "采集组_A", " 试验-1 ", "a\u0301", strings.Repeat("𠮷", 10)} {
		if !ValidName(name) {
			t.Errorf("rejected %q", name)
		}
	}
	for _, name := range []string{"", " ", ".甲", "@甲", "a b", "HOST", "aLL", "AdMin", "aр", "Aα", "αЯ", strings.Repeat("𠮷", 11)} {
		if ValidName(name) {
			t.Errorf("accepted %q", name)
		}
	}
	s := openTest(t, t.TempDir())
	for _, title := range []string{"   ", strings.Repeat("😃", 18) + "a"} {
		if _, err := s.CreateGroup(t.Context(), title, "owner", "甲"); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted title %q: %v", title, err)
		}
	}
	if _, err := s.CreateGroup(t.Context(), strings.Repeat("😃", 18), "owner", "甲"); err != nil {
		t.Fatal(err)
	}
}

func TestGroupMigrationV1(t *testing.T) {
	dir := t.TempDir()
	// Build a v1 database with the original message/key-check layout.
	db, err := gorm.Open(sqlite.Dialector{DriverName: "sqlite", DSN: filepath.Join(dir, "tongpin.db")}, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	block, err := aes.NewCipher(testKey)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Migrator().CreateTable(&schemaVersion{}, &messageRow{}); err != nil {
		t.Fatal(err)
	}
	if err = db.Create(&schemaVersion{Version: 1, KeyCheck: aead.Seal(nil, nil, nil, []byte("tongpin/schema/1"))}).Error; err != nil {
		t.Fatal(err)
	}
	old := &Store{db: db, seal: aead}
	in := sample()
	in.Files = nil
	m, err := old.Send(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Open(dir, make([]byte, 32)); err == nil {
		s.Close()
		t.Fatal("wrong key accepted")
	}
	if db.Migrator().HasTable(&groupRow{}) {
		t.Fatal("migrated without validating key")
	}
	if err = pool.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, dir)
	receipt, err := s.Receipt(t.Context(), in.Sender, in.RequestID)
	if err != nil || receipt.ID != m.ID || receipt.Text != m.Text {
		t.Fatal("v1 receipt lost", err)
	}
	if _, err = s.JoinGroup(t.Context(), in.GroupID, "guest", "访客"); !errors.Is(err, ErrMissing) {
		t.Fatal("orphan group claimed", err)
	}
	if _, err = s.CreateGroup(t.Context(), "迁移验证", "owner", "群主"); err != nil {
		t.Fatal(err)
	}
	if s.ServerID() == "" || openTest(t, dir).ServerID() != s.ServerID() {
		t.Fatal("inconsistent migrated identity")
	}
}
