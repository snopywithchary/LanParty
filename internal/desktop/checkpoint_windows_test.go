package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/profile"
)

func TestCheckpointWarningRecovers(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, Hooks{})
	m.Start()
	defer func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	// A persistent reader denies replacement. A failed write must leave
	// the previous checkpoint usable, even if the latest state changes.
	reader, err := os.Open(filepath.Join(dir, "profiles.dat"))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	const other = "已有的迁移提醒"
	const warning = "本机身份或草稿保存失败"
	m.mu.Lock()
	m.warning = other
	m.saved.Silent = true
	m.publish(true)
	m.mu.Unlock()
	waitForWarning := func(failed bool) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for {
			got := m.snapshot()["warning"].(string)
			if strings.Contains(got, warning) == failed {
				if !strings.Contains(got, other) {
					t.Fatalf("unrelated reminder was lost: %q", got)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("save warning did not reach failed=%t, got %q", failed, got)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitForWarning(true)
	if got, err := profile.Open(dir).Load(); err != nil || got.Silent {
		t.Fatal("failed write replaced last readable checkpoint", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.saved.Preview = true
	m.publish(true)
	m.mu.Unlock()
	waitForWarning(false)
	if got, err := profile.Open(dir).Load(); err != nil || !got.Silent || !got.Preview {
		t.Fatal("latest state not recovered", err)
	}
	if got := m.snapshot()["warning"]; got != other {
		t.Fatalf("successful recovery should only clear the save warning, got %q", got)
	}
}
