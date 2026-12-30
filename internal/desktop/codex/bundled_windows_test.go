package codex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateAdapter(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	private := filepath.Join(base, "acp")
	if err = os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	create := func(file string) string {
		if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	host := create(filepath.Join(private, "node.exe"))
	if _, err = resolveAdapterAt(base, ""); !errors.Is(err, ErrACP) {
		t.Fatal("incomplete bundle allowed")
	}
	entry := create(filepath.Join(private, "codex-acp.mjs"))
	custom := create(filepath.Join(base, "other.exe"))
	for _, path := range []string{"", entry} {
		a, err := resolveAdapterAt(base, path)
		if err != nil || !a.Bundled || a.Path != host || len(a.Args) != 1 || a.Args[0] != entry {
			t.Fatalf("builtin: %v", err)
		}
		if err = (Config{CWD: base, ACP: a, Exe: custom}).CheckACP(t.Context()); !errors.Is(err, ErrACP) {
			t.Fatal("allowed project executable", err)
		}
	}
	a, err := resolveAdapterAt(base, custom)
	if err != nil || a.Bundled || a.Path != custom || len(a.Args) != 0 {
		t.Fatalf("override: %v", err)
	}
}
