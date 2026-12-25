package server

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAtomicWebRefresh(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, raw []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(version string) {
		files := map[string]string{}
		for file := range types {
			raw := []byte(version + "/client.js")
			write(file, raw)
			files[file] = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
		raw, _ := json.Marshal(map[string]any{"api": 2, "files": files})
		write("release.json", raw)
	}
	publish("a")
	w, err := OpenWeb(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	first := w.current.id
	publish("b")
	page, err := w.asset("index.html", "")
	if err != nil || !strings.HasPrefix(string(page), "b/ui/") || first == w.current.id {
		t.Fatal("refresh", err)
	}
	old, err := w.asset("client.js", first)
	if err != nil || old[0] != 'a' {
		t.Fatal("mixed releases")
	}
	write("release.json", []byte("{}"))
	if _, err = w.asset("index.html", ""); err == nil {
		t.Fatal("accepted invalid release")
	}
	publish("a")
	if _, err = w.asset("index.html", ""); err != nil || first != w.current.id {
		t.Fatal("rollback", err)
	}
}
