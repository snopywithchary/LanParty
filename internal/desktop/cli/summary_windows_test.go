package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSummaryDiscoveryUsesIsolatedProbe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex.exe")
	if err := os.WriteFile(exe, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	probe := func(ctx context.Context, path string) (string, error) {
		calls++
		if path != exe {
			t.Fatalf("unexpected CLI %s", path)
		}
		return "isolated", nil
	}
	info, err := ResolveSummary(t.Context(), exe, probe)
	if err != nil || info.Version != "isolated" || info.Source != Manual || calls != 1 {
		t.Fatalf("probe: %v %+v", err, info)
	}
	if _, err := ResolveSummary(t.Context(), filepath.Join(dir, "missing.exe"), probe); err == nil || calls != 1 {
		t.Fatal("invalid manual path fell through")
	}
}
