package binding

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/protection"
)

func TestExplicitDisablePreservesUnreadableRecord(t *testing.T) {
	s := Open(t.TempDir())
	a := account(t, "first", "1234567890")
	b := account(t, "second", "1234567891")
	legacy(t, s, a, "managed")
	ca, cb := config(t, a), config(t, b)
	cb.Thread = "01020304-1234-5678-9012-000000000003"
	if err := s.Save(a, State{Config: &ca}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(b, State{Config: &cb}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.dir, "groups", a.Key)
	path := filepath.Join(dir, filename)
	other := filepath.Join(s.dir, "groups", b.Key, filename)
	foreign := read(t, other)
	damaged := read(t, path)
	damaged[len(damaged)-1] ^= 1
	backups := func() []string {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) == ".unreadable" {
				paths = append(paths, filepath.Join(dir, entry.Name()))
			}
		}
		return paths
	}
	for i, raw := range [][]byte{damaged, foreign} {
		write(t, path, raw)
		if _, err := s.Load(a); err == nil {
			t.Fatal("unsafe record was read")
		}
		if _, err := s.Legacy(a); err == nil {
			t.Fatal("legacy fallback activated")
		}
		if err := s.Save(a, State{Config: &ca}); err == nil {
			t.Fatal("routine save replaced unreadable record")
		}
		if !bytes.Equal(read(t, path), raw) || len(backups()) != i {
			t.Fatal("routine access changed unreadable record")
		}
		if err := s.Clear(a); err != nil {
			t.Fatal(err)
		}
		files := backups()
		matched := false
		for _, file := range files {
			if bytes.Equal(read(t, file), raw) {
				matched = true
			}
		}
		if !matched || len(files) != i+1 {
			t.Fatal("exact encrypted source was not preserved")
		}
		db := Open(s.dir)
		if st, err := db.Load(a); err != nil || st.Config != nil || st.Fork != nil || len(st.Pending) != 0 {
			t.Fatal("backup became an active record")
		}
		if c, err := db.Legacy(a); err != nil || c != nil {
			t.Fatal("disabled assistant restored from original")
		}
		if !bytes.Equal(read(t, other), foreign) {
			t.Fatal("other account changed")
		}
	}
}

func TestRollbackKeepsPreviousPendingUntilCommit(t *testing.T) {
	s := Open(t.TempDir())
	a := account(t, "first", "1234567890")
	c := config(t, a)
	if err := s.Save(a, State{Config: &c}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	pending := Pending{Version: c.Version, Kind: "reply", ThreadID: c.Thread, ClientID: "old-client", TurnID: "old-turn",
		RequestID: "wake-prior", StartedAt: now, Deadline: now.Add(time.Minute), Attempted: true,
		Messages: json.RawMessage(`[{"id":"prior"}]`), Files: []string{"1234567890123456789012"}}
	if err := s.Save(a, State{Config: &c, Pending: []Pending{pending}}); err != nil {
		t.Fatal(err)
	}
	cfg := c
	cfg.Version, cfg.Mode, cfg.Managed, cfg.Thread = "replacement", "fork", false, original
	fork := Fork{Source: original, RequestID: "one", Config: cfg}
	begin := func() {
		t.Helper()
		if err := s.Save(a, State{Fork: &fork}); err != nil {
			t.Fatal(err)
		}
		st, err := Open(s.dir).Load(a)
		if err != nil || st.Fork == nil || len(st.Pending) != 0 {
			t.Fatal("unresolved fork exposed an old task")
		}
	}
	begin()
	if err := Open(s.dir).Abort(a, fork.RequestID); err != nil {
		t.Fatal(err)
	}
	st, err := Open(s.dir).Load(a)
	if err != nil || st.Fork != nil || st.Config == nil || st.Config.Version != c.Version || len(st.Pending) != 1 {
		t.Fatal("abort lost previous binding or checkpoint")
	}
	got := st.Pending[0]
	if got.ClientID != pending.ClientID || got.TurnID != pending.TurnID || !got.Attempted || got.RequestID != pending.RequestID ||
		!got.Deadline.Equal(pending.Deadline) || len(got.Files) != 1 || got.Files[0] != pending.Files[0] {
		t.Fatal("incomplete rollback")
	}
	fork.RequestID = "two"
	begin()
	cfg.Mode, cfg.Managed, cfg.Thread = "managed", true, "01020304-1234-5678-9012-000000000003"
	if err = s.Save(a, State{Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	st, err = Open(s.dir).Load(a)
	if err != nil || st.Config == nil || st.Config.Version != cfg.Version || st.Fork != nil || len(st.Pending) != 0 {
		t.Fatal("old pending task crossed binding versions")
	}
	raw, err := protection.Open(read(t, filepath.Join(s.dir, "groups", a.Key, filename)))
	defer clear(raw)
	if err != nil || bytes.Contains(raw, []byte(pending.ClientID)) {
		t.Fatal("committed change retained rollback tasks")
	}
}
