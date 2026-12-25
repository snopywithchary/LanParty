package backup

import (
	"os"
	"path/filepath"
	"testing"

	"tongpin.local/lan/internal/server/data"
	"tongpin.local/lan/internal/server/store"
)

func TestOfflineWriteDoesNotInitializeDamagedDB(t *testing.T) {
	dir := t.TempDir()
	d, err := data.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, database)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = Offline(t.Context(), dir, true, func(*store.Store, store.AuditReport) error {
		t.Fatal("empty database passed validation")
		return nil
	})
	if err == nil {
		t.Fatal("accepted a zero length database")
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatal("reinitialized damaged database", err)
	}
}
