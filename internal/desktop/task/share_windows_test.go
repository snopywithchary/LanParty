package task

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSelectedFilesStayLocalAndPrivate(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "同频数据")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(home, "profiles.dat")
	if err := os.WriteFile(private, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias.bin")
	if err := os.Link(private, alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{private, alias, home, alias + ":stream", `\\invalid.example\share\remote.txt`} {
		if _, err := ReadSelected(t.Context(), home, []string{path}); err == nil {
			t.Fatal("accepted private, linked or nonlocal file")
		}
	}
	if _, err := Share(t.Context(), nil, "", []Attachment{{Name: "report.txt", Data: []byte("password=synthetic-only")}}); err == nil {
		t.Fatal("sensitive attachment reached upload")
	}
}
