package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"tongpin.local/lan/internal/server/data"
	"tongpin.local/lan/internal/server/store"
)

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected output", path, err)
	}
}

func setup(t *testing.T) (string, string, store.Message) {
	t.Helper()
	ctx := t.Context()
	src := filepath.Join(tempDir(t), "源库 #中文")
	lock, err := data.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	db, err := store.Open(src, lock.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g, err := db.CreateGroup(ctx, "测试群", "test-user", "小甲")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := db.Send(ctx, store.Input{
		Sender:    store.Sender{GroupID: g.ID, MemberID: g.OwnerID, Role: "human"},
		RequestID: rand.Text(), From: "小甲", Text: "不要把正文写入清单",
		Files: []store.Attachment{{ID: "attachment-00000000001", Name: "内部记录.md", Type: "application/octet-stream", Data: []byte("资料")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return src, db.ServerID(), msg
}

func TestOfflineRoundTrip(t *testing.T) {
	ctx := t.Context()
	src, sid, msg := setup(t)
	orphan := rand.Text()
	write(t, filepath.Join(src, "files", orphan), []byte("not a referenced object"))
	parent := tempDir(t)
	copyPath := filepath.Join(parent, "备份")
	out := filepath.Join(parent, "还原")
	r, err := Create(ctx, src, copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Objects) != 1 {
		t.Fatal("expected a single referenced object")
	}
	absent(t, filepath.Join(copyPath, "files", orphan))
	absent(t, filepath.Join(copyPath, "server.lock"))
	seal := read(t, filepath.Join(copyPath, manifest))
	if bytes.Contains(seal, []byte(msg.Text)) || bytes.Contains(seal, []byte(msg.Files[0].Name)) {
		t.Fatal("manifest contains private data")
	}
	before := read(t, filepath.Join(copyPath, database))
	if _, err = Verify(ctx, copyPath); err != nil {
		t.Fatal(err)
	}
	if _, err = Restore(ctx, copyPath, out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, read(t, filepath.Join(copyPath, database))) || !bytes.Equal(seal, read(t, filepath.Join(copyPath, manifest))) {
		t.Fatal("changed backup")
	}
	absent(t, filepath.Join(copyPath, "server.lock"))
	absent(t, filepath.Join(out, manifest))
	d, err := data.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	db, err := store.Open(out, d.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if db.ServerID() != sid {
		t.Fatal("instance changed")
	}
	got, err := db.Receipt(ctx, msg.Sender, msg.RequestID)
	if err != nil || got.ID != msg.ID || got.Text != msg.Text {
		t.Fatal("lost receipt", err)
	}
	body, err := db.ReadFile(ctx, msg.GroupID, msg.ID, msg.Files[0].ID)
	if err != nil || string(body) != "资料" {
		t.Fatal("attachment changed", err)
	}
}

func TestSharedObjectRoundTrip(t *testing.T) {
	ctx := t.Context()
	src, _, first := setup(t)
	d, err := data.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(src, d.Key)
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.CreateGroup(ctx, "另一个群", "second-user", "小乙")
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.Send(ctx, store.Input{
		Sender: store.Sender{GroupID: g.ID, MemberID: g.OwnerID, Role: "human"}, RequestID: rand.Text(), From: "小乙",
		Files: []store.Attachment{{ID: rand.Text(), Name: "另一个名称.txt", Data: []byte("资料")}},
	})
	if err = errors.Join(err, db.Close(), d.Close()); err != nil {
		t.Fatal(err)
	}
	dir := tempDir(t)
	backup, out := filepath.Join(dir, "shared"), filepath.Join(dir, "restored")
	r, err := Create(ctx, src, backup)
	if err != nil || len(r.Objects) != 1 || len(r.Groups) != 2 {
		t.Fatal(r, err)
	}
	if _, err = Restore(ctx, backup, out); err != nil {
		t.Fatal(err)
	}
	d, err = data.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	db, err = store.Open(out, d.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, m := range []store.Message{first, second} {
		f, err := db.LoadAttachment(ctx, m.GroupID, m.Files[0].ID, "")
		if err != nil || string(f.Data) != "资料" || f.Name != m.Files[0].Name {
			t.Fatal(f, err)
		}
	}
}

func TestDamagedBackupDoesNotPublish(t *testing.T) {
	ctx := t.Context()
	src, _, _ := setup(t)
	root := tempDir(t)
	path := filepath.Join(root, "copy")
	r, err := Create(ctx, src, path)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	for _, name := range []string{manifest, envelope, database, filepath.Join("files", r.Objects[0])} {
		file := filepath.Join(path, name)
		original := read(t, file)
		write(t, file, []byte("damaged"))
		if _, err := Restore(ctx, path, target); err == nil {
			t.Fatal("accepted damage to", name)
		}
		absent(t, target)
		write(t, file, original)
	}
	if err = os.Remove(filepath.Join(path, "files", r.Objects[0])); err != nil {
		t.Fatal(err)
	}
	if _, err = Verify(ctx, path); err == nil {
		t.Fatal("accepted missing object")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatal("leaked staging data", err)
	}
}

func TestRejectUnsafePathsAndLiveSource(t *testing.T) {
	ctx := t.Context()
	src, _, _ := setup(t)
	root := tempDir(t)
	dst := filepath.Join(root, "target")
	lock, err := data.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Create(ctx, src, dst); !errors.Is(err, data.ErrInUse) {
		lock.Close()
		t.Fatal("expected exclusive lock", err)
	}
	lock.Close()
	absent(t, dst)
	if _, err = Create(ctx, src, filepath.Join(src, "child")); err == nil {
		t.Fatal("accepted nested output")
	}
	if _, err = Create(ctx, src, root); err == nil {
		t.Fatal("accepted existing output")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = Create(cancelled, src, dst); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	absent(t, dst)
	legacy := tempDir(t)
	write(t, filepath.Join(legacy, "rooms.json"), []byte("[]"))
	if _, err = Create(ctx, legacy, dst); err == nil {
		t.Fatal("accepted old directory")
	}
	absent(t, filepath.Join(legacy, "server.lock"))
	t.Run("hardlink", func(t *testing.T) {
		if err := os.Link(filepath.Join(src, envelope), filepath.Join(root, "alias")); err != nil {
			if errors.Is(err, os.ErrPermission) {
				t.Skip("当前环境不允许创建硬链接")
			}
			t.Fatal(err)
		}
		if _, err := Create(ctx, src, dst); err == nil {
			t.Fatal("accepted hardlinked key")
		}
		absent(t, dst)
	})
}

func TestStagingCancellationCollisionAndLinks(t *testing.T) {
	source := tempDir(t)
	marker := filepath.Join(source, "settings.json")
	write(t, marker, []byte("legacy source"))
	parent := tempDir(t)
	target := filepath.Join(parent, "new")
	var scratch string
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := Stage(ctx, source, target, func(_ context.Context, src, stage string) (report, error) {
		scratch = stage
		if !filepath.IsAbs(src) || !IsPending(stage) || !IsPending(filepath.Join(stage, "files")) {
			t.Fatal("unmarked staging directory")
		}
		write(t, filepath.Join(stage, "db"), []byte("partial"))
		cancel()
		return report{}, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	absent(t, target)
	absent(t, scratch)
	_, err = Stage(t.Context(), source, target, func(_ context.Context, src, stage string) (report, error) {
		scratch = stage
		write(t, target, []byte("other process"))
		return report{}, nil
	})
	if err == nil || string(read(t, target)) != "other process" {
		t.Fatal("overwrote late destination")
	}
	absent(t, scratch)
	if string(read(t, marker)) != "legacy source" {
		t.Fatal("modified input")
	}
	if _, err := Stage(t.Context(), source, filepath.Join(parent, pendingPrefix+"old"), nil); err == nil {
		t.Fatal("staging target allowed")
	}
}

// An app-container TEMP can be behind a junction. Use a private scratch
// directory in the package in this case, keeping production checks intact.
func tempDir(t *testing.T) string {
	t.Helper()
	if _, err := directory(os.TempDir(), nil); err != nil {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMP", wd)
		t.Setenv("TEMP", wd)
		t.Setenv("TMPDIR", wd)
	}
	return t.TempDir()
}

func TestCheckLeavesSourceUnchanged(t *testing.T) {
	src, id, _ := setup(t)
	path := filepath.Join(src, database)
	before := read(t, path)
	ctx := t.Context()
	r, err := Check(ctx, src)
	if err != nil || r.ServerID != id {
		t.Fatal("check", err)
	}
	if !bytes.Equal(before, read(t, path)) {
		t.Fatal("check modified source")
	}
	if _, err = Create(ctx, src, ""); err == nil {
		t.Fatal("empty backup target")
	}
	if _, err = Restore(ctx, src, ""); err == nil {
		t.Fatal("empty restore target")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err = Check(ctx, src); err == nil {
		t.Fatal("accepted missing database")
	}
	absent(t, path)
}

func TestCommittedWALAfterCrash(t *testing.T) {
	if dir := os.Getenv("TONGPIN_BACKUP_CRASH_CHILD"); dir != "" {
		d, err := data.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(dir, d.Key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.CreateGroup(t.Context(), "临时群", "user", "甲"); err != nil {
			t.Fatal(err)
		}
		os.Exit(19)
	}
	root := tempDir(t)
	src := filepath.Join(root, "interrupted")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCommittedWALAfterCrash$")
	cmd.Env = append(os.Environ(), "TONGPIN_BACKUP_CRASH_CHILD="+src)
	out, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 19 {
		t.Fatalf("%v %s", err, out)
	}
	wal := filepath.Join(src, database+"-wal")
	original := read(t, wal)
	if len(original) == 0 {
		t.Fatal("expected pending WAL pages")
	}
	target := filepath.Join(root, "snapshot")
	r, err := Create(t.Context(), src, target)
	if err != nil || len(r.Groups) != 1 {
		t.Fatal("committed WAL data missing", err)
	}
	if !bytes.Equal(read(t, wal), original) {
		t.Fatal("source WAL changed")
	}
	absent(t, filepath.Join(target, database+"-wal"))
	if _, err = Verify(t.Context(), target); err != nil {
		t.Fatal(err)
	}
}
