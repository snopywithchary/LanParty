package store

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gorm.io/gorm"
)

func checkObjectCount(t *testing.T, s *Store, want int) {
	t.Helper()
	files, err := os.ReadDir(s.files)
	if err != nil || len(files) != want {
		t.Fatalf("physical files = %d, want %d: %v", len(files), want, err)
	}
}

func TestContentSharing(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := openTest(t, dir)
	a, err := s.CreateGroup(ctx, "A", "alice", "甲")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateGroup(ctx, "B", "bob", "乙")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("identical content")
	send := func(g Group, names ...string) Message {
		t.Helper()
		in := Input{Sender: Sender{g.ID, g.OwnerID, "human"}, RequestID: rand.Text()}
		for _, name := range names {
			in.Files = append(in.Files, Attachment{ID: rand.Text(), Name: name, Data: data})
		}
		m, e := s.Send(ctx, in)
		if e != nil {
			t.Fatal(e)
		}
		return m
	}
	first := send(a, "a.txt", "b.txt")
	second := send(a, "a.txt")
	third := send(b, "c.txt")
	checkObjectCount(t, s, 1)
	if first.ID == second.ID || first.Files[0].ID == second.Files[0].ID {
		t.Fatal("independent messages were merged")
	}
	if _, err = s.LoadAttachment(ctx, b.ID, first.Files[0].ID, ""); !errors.Is(err, ErrMissing) {
		t.Fatal("cross-group access", err)
	}
	if _, err = s.LoadAttachment(ctx, a.ID, first.Files[0].ID, b.OwnerID); !errors.Is(err, ErrMissing) {
		t.Fatal("cross-sender access", err)
	}
	for id, n := range map[string]int64{a.ID: 3, b.ID: 1} {
		if count, size, e := s.Usage(ctx, id); e != nil || count != n || size != n*int64(len(data)) {
			t.Fatal(count, size, e)
		}
	}
	r, err := s.Audit(ctx)
	if err != nil || len(r.Objects) != 1 {
		t.Fatal(r, err)
	}
	s = openTest(t, dir)
	send(b, "new name.bin")
	checkObjectCount(t, s, 1)
	for _, m := range []Message{first, second, third} {
		for _, ref := range m.Files {
			f, e := s.LoadAttachment(ctx, m.GroupID, ref.ID, "")
			if e != nil || !bytes.Equal(f.Data, data) || f.Name != ref.Name || f.ID != ref.ID {
				t.Fatal("lost reference", e)
			}
		}
	}
	data = []byte("different content")
	send(b, "c.txt")
	checkObjectCount(t, s, 2)
}

func TestSharedObjectRollback(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, t.TempDir())
	in := sample()
	first, err := s.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.RequestID = rand.Text()
	in.Files[0].ID = "new-upload"
	in.Files = append(in.Files, Attachment{ID: "different", Name: "new.txt", Data: []byte("new")})
	in.ReplyTo = "missing"
	if _, err = s.Send(ctx, in); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	checkObjectCount(t, s, 1)
	if body, err := s.ReadFile(ctx, first.GroupID, first.ID, first.Files[0].ID); err != nil || !bytes.Equal(body, in.Files[0].Data) {
		t.Fatal("rollback removed an existing object", err)
	}
	in.ReplyTo = ""
	if _, err = s.Send(ctx, in); err != nil {
		t.Fatal(err)
	}
	checkObjectCount(t, s, 2)
}

// Construct a v4 database with two independently encrypted copies. A failed
// upgrade must leave both ciphertexts and the original references intact.
func TestObjectUpgradeAtomic(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	s := openTest(t, dir)
	in := sample()
	group, err := s.CreateGroup(ctx, "旧库", in.MemberID, "甲")
	if err != nil {
		t.Fatal(err)
	}
	in.GroupID = group.ID
	for i := 0; i < 3; i++ {
		in.RequestID = rand.Text()
		in.Files[0].ID = rand.Text()
		if i == 2 {
			in.Files[0].Data = []byte("other")
		}
		if _, err = s.Send(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	var rows []messageRow
	if err = s.db.Order("seq").Find(&rows).Error; err != nil || len(rows) != 3 {
		t.Fatal(err)
	}
	p, err := s.decode(rows[1])
	if err != nil {
		t.Fatal(err)
	}
	p.Objects[0], err = s.writeObject(sample().Files[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.db.Model(&rows[1]).Update("payload", s.seal.Seal(nil, nil, raw, rows[1].label())).Error; err != nil {
		t.Fatal(err)
	}
	if err = s.db.Migrator().DropTable(&objectRow{}); err != nil {
		t.Fatal(err)
	}
	if err = s.db.Where("version = ?", 5).Delete(&schemaVersion{}).Error; err != nil {
		t.Fatal(err)
	}
	old, err := OpenSnapshot(dir, testKey)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	before, err := old.Audit(ctx)
	if err != nil || len(before.Objects) != 3 {
		t.Fatal(before, err)
	}
	last, err := s.decode(rows[2])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.files, last.Objects[0])
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if damaged, err := Open(dir, testKey); err == nil {
		damaged.Close()
		t.Fatal("accepted damaged legacy attachment")
	}
	if s.db.Migrator().HasTable(&objectRow{}) {
		t.Fatal("partial upgrade")
	}
	checkObjectCount(t, s, 3)
	if err = os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	// Simulate a stop after COMMIT, before a single duplicate was removed.
	if err = s.db.Transaction(func(tx *gorm.DB) error {
		return s.initObjects(tx, false)
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := OpenSnapshot(dir, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if err = snap.Close(); err != nil {
		t.Fatal(err)
	}
	checkObjectCount(t, s, 3)
	upgraded := openTest(t, dir)
	after, err := upgraded.Audit(ctx)
	if err != nil || !reflect.DeepEqual(before.Groups, after.Groups) || len(after.Objects) != 2 {
		t.Fatal("upgrade changed history", after, err)
	}
	checkObjectCount(t, upgraded, 2)
	if err = upgraded.db.Model(&objectRow{}).Where("token = ?", last.Objects[0]).Update("tag", "invalid").Error; err != nil {
		t.Fatal(err)
	}
	if _, err = upgraded.Audit(ctx); err == nil {
		t.Fatal("ignored damaged object index")
	}
}

func TestSharedObjectDamage(t *testing.T) {
	s := openTest(t, t.TempDir())
	in := sample()
	if _, err := s.Send(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	var obj objectRow
	if err := s.db.Take(&obj).Error; err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.files, obj.Token)
	if err := os.WriteFile(path, bytes.Repeat([]byte{0}, len(in.Files[0].Data)+s.seal.Overhead()), 0600); err != nil {
		t.Fatal(err)
	}
	in.RequestID = rand.Text()
	in.Files[0].ID = rand.Text()
	if _, err := s.Send(t.Context(), in); err == nil {
		t.Fatal("corrupt object was shared")
	}
	checkObjectCount(t, s, 1)
	if n, _, err := s.Usage(t.Context(), in.GroupID); n != 1 || err != nil {
		t.Fatal(n, err)
	}
}

func TestContentConcurrent(t *testing.T) {
	dir := t.TempDir()
	a, b := openTest(t, dir), openTest(t, dir)
	ctx := t.Context()
	start := make(chan struct{})
	done := make(chan error, 8)
	for i := range 8 {
		go func() {
			in := sample()
			in.RequestID = rand.Text()
			in.Files[0].ID = rand.Text()
			<-start
			s := []*Store{a, b}[i%2]
			m, err := s.Send(ctx, in)
			if err == nil {
				var data []byte
				data, err = s.ReadFile(ctx, m.GroupID, m.ID, m.Files[0].ID)
				if err == nil && !bytes.Equal(data, in.Files[0].Data) {
					err = ErrInvalid
				}
			}
			done <- err
		}()
	}
	close(start)
	for range 8 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	checkObjectCount(t, a, 1)
	if n, _, err := a.Usage(ctx, sample().GroupID); n != 8 || err != nil {
		t.Fatal(n, err)
	}
}
