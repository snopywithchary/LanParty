package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestArchiveUpgradeV2(t *testing.T) {
	dir := t.TempDir()
	db, err := gorm.Open(sqlite.Dialector{DriverName: "sqlite", DSN: filepath.Join(dir, "tongpin.db")}, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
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
	seal, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{db: db, seal: seal, files: filepath.Join(dir, "files")}
	if err = os.Mkdir(old.files, 0700); err != nil {
		t.Fatal(err)
	}
	if err = db.Transaction(old.initChat); err != nil {
		t.Fatal(err)
	}
	in := sample()
	files, err := describe(in)
	if err != nil {
		t.Fatal(err)
	}
	p := newPayload(in, files)
	token, err := old.writeObject(in.Files[0].Data)
	p.Objects = []string{token}
	if err != nil {
		t.Fatal(err)
	}
	p.ID, p.Seq = "old-id", 1
	row := messageRow{GroupID: p.GroupID, ID: p.ID, MemberID: p.MemberID, Role: p.Role, Seq: p.Seq, RequestID: &p.RequestID}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	// v2 used exported field names in its encrypted file descriptors.
	for field, oldName := range map[string]string{"id": "ID", "name": "Name", "size": "Size", "digest": "Digest", "type": "Type"} {
		raw = bytes.ReplaceAll(raw, []byte("\""+field+"\":"), []byte("\""+oldName+"\":"))
	}
	row.Payload = seal.Seal(nil, nil, raw, row.label())
	if err = db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	damaged := messageRow{GroupID: "later", Seq: 1, ID: "damaged", Payload: []byte("bad")}
	if err = db.Create(&damaged).Error; err != nil {
		t.Fatal(err)
	}
	if broken, err := Open(dir, testKey); err == nil {
		broken.Close()
		t.Fatal("damaged database upgraded")
	}
	if db.Migrator().HasTable(&fileRow{}) {
		t.Fatal("partial schema after failed backfill")
	}
	if err = db.Delete(&damaged).Error; err != nil {
		t.Fatal(err)
	}
	if err = pool.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, dir)
	f, err := s.LoadAttachment(t.Context(), in.GroupID, files[0].ID, in.MemberID)
	if err != nil || f.Name != files[0].Name || !bytes.Equal(f.Data, in.Files[0].Data) || old.ServerID() != s.ServerID() {
		t.Fatal("identity or v2 file lost", err)
	}
	if m, err := s.Send(t.Context(), in); err != nil || m.ID != p.ID {
		t.Fatal("receipt lost", err)
	}
	n, size, err := s.Usage(t.Context(), in.GroupID)
	if err != nil || n != 1 || size != int64(files[0].Size) {
		t.Fatal(n, size, err)
	}
}

func TestFailedAttachmentCommitLeavesNoDownload(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, t.TempDir())
	in := sample()
	// Simulate a volume rejecting a new object without filling the user's disk.
	dir := s.files
	s.files = filepath.Join(dir, "unavailable")
	if _, err := s.Send(ctx, in); err == nil {
		t.Fatal("file write unexpectedly succeeded")
	}
	s.files = dir
	if err := s.db.Create(&fileRow{GroupID: in.GroupID, ID: "existing", MessageID: "first", Size: MaxGroupBytes}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, in); !errors.Is(err, ErrFileQuota) {
		t.Fatal("missing quota recheck", err)
	}
	if _, err := s.Receipt(ctx, in.Sender, in.RequestID); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	if _, err := s.LoadAttachment(ctx, in.GroupID, in.Files[0].ID, ""); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	if n, err := s.LatestSeq(ctx, in.GroupID); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("orphaned upload", err)
	}
	in.GroupID = "different-group"
	first, err := s.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.RequestID = "a-different-request"
	if _, err := s.Send(ctx, in); !errors.Is(err, ErrConflict) {
		t.Fatal("file id published twice", err)
	}
	if _, err := s.LoadAttachment(ctx, in.GroupID, "v1", "other-user"); !errors.Is(err, ErrMissing) {
		t.Fatal("unauthorized replay", err)
	}
	rows, err := s.History(ctx, in.GroupID, 0)
	if err != nil || len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatal(err)
	}
}

func TestRepeatedUploadReceipt(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir)
	ctx, in := t.Context(), sample()
	msg, err := s.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	token := "second-upload"
	in.Files[0].ID = token
	if got, err := s.Send(ctx, in); err != nil || got.ID != msg.ID {
		t.Fatal("deduplicating new upload", err)
	}
	reopened := openTest(t, dir)
	if f, err := reopened.LoadAttachment(ctx, in.GroupID, token, in.MemberID); err != nil || f.ID != msg.Files[0].ID || !bytes.Equal(f.Data, in.Files[0].Data) {
		t.Fatal("lost retry after reopen", err)
	}
	for _, owner := range []string{"", "different-user"} {
		if _, err := reopened.LoadAttachment(ctx, in.GroupID, token, owner); !errors.Is(err, ErrMissing) {
			t.Fatal("retry id leaked", err)
		}
	}
	if n, size, err := reopened.Usage(ctx, in.GroupID); err != nil || n != 1 || size != int64(msg.Files[0].Size) {
		t.Fatal(n, size, err)
	}
}
