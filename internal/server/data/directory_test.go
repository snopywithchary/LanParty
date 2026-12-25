package data

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func openTest(t *testing.T, dir string) *Directory {
	t.Helper()
	d, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d
}

func TestKeyAndLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "同频 数据")
	first := openTest(t, dir)
	key := bytes.Clone(first.Key)
	if len(key) != 32 || bytes.Equal(key, make([]byte, 32)) {
		t.Fatal("invalid key")
	}
	disk, err := os.ReadFile(filepath.Join(dir, keyName))
	if err != nil || len(disk) == 0 || bytes.Contains(disk, key) {
		t.Fatal("key was not protected", err)
	}
	if other, err := Open(dir); !errors.Is(err, ErrInUse) {
		if other != nil {
			other.Close()
		}
		t.Fatal("second instance was not rejected", err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Key, make([]byte, 32)) {
		t.Fatal("key retained after close")
	}
	second := openTest(t, dir)
	if !bytes.Equal(key, second.Key) {
		t.Fatal("lost key on reopen")
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(key, openTest(t, t.TempDir()).Key) {
		t.Fatal("unrelated directories share a key")
	}
}

func TestProcessExclusionAndCrash(t *testing.T) {
	if path := os.Getenv("TONGPIN_DATA_TEST_DIR"); path != "" {
		d, err := Open(path)
		if errors.Is(err, ErrInUse) {
			os.Exit(21)
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Key) != 32 {
			t.Fatal("no key")
		}
		os.Exit(22) // No Close or deferred cleanup.
	}
	dir := t.TempDir()
	first := openTest(t, dir)
	key := bytes.Clone(first.Key)
	child := func(want int) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProcessExclusionAndCrash$")
		cmd.Env = append(os.Environ(), "TONGPIN_DATA_TEST_DIR="+dir)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != want {
			t.Fatalf("expected exit %d: %v %s", want, err, out)
		}
	}
	child(21)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	child(22)
	if !bytes.Equal(openTest(t, dir).Key, key) {
		t.Fatal("crash changed key")
	}
}

func TestRejectExistingDataWithoutModifyingIt(t *testing.T) {
	for _, name := range []string{"settings.json", "rooms.json", "memberships.dat", "other.txt", "tongpin.db", "tongpin.db-wal", "server.key"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, name)
			original := []byte("bad-data")
			if err := os.WriteFile(file, original, 0600); err != nil {
				t.Fatal(err)
			}
			if d, err := Open(dir); err == nil {
				d.Close()
				t.Fatal("unexpectedly opened directory")
			}
			raw, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(raw, original) {
				t.Fatal("existing file modified", err)
			}
			if name != keyName {
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != 1 {
					t.Fatal("created new files in rejected directory", err)
				}
			}
		})
	}
}

func TestMissingDatabaseRequiresRecovery(t *testing.T) {
	for _, name := range []string{"files/object", "tongpin.db-wal", "tongpin.db-shm", "tongpin.db-journal"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			initial := openTest(t, dir)
			key := bytes.Clone(initial.Key)
			if err := initial.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "files"), 0700); err != nil {
				t.Fatal(err)
			}
			// A key and an empty files directory are valid before the first DB open.
			retry := openTest(t, dir)
			if !bytes.Equal(retry.Key, key) {
				t.Fatal("retry changed key")
			}
			if err := retry.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			if d, err := Open(dir); err == nil {
				d.Close()
				t.Fatal("opened incomplete directory")
			} else if !strings.Contains(err.Error(), "恢复") {
				t.Fatal("missing recovery advice", err)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != "existing" {
				t.Fatal("modified existing data", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "tongpin.db")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unexpected database", err)
			}
			// Directory validation should now allow the store to verify its DB.
			if err := os.WriteFile(filepath.Join(dir, "tongpin.db"), []byte("restored"), 0600); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(openTest(t, dir).Key, key) {
				t.Fatal("recovery changed key")
			}
		})
	}
}
