package binding

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/protection"
)

const original = "01020304-1234-5678-9012-000000000001"
const branch = "01020304-1234-5678-9012-000000000002"

func account(t *testing.T, key, room string) profile.Account {
	t.Helper()
	secret, err := client.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	uid, err := client.MemberID(secret)
	if err != nil {
		t.Fatal(err)
	}
	return profile.Account{Key: key, Origin: "http://127.0.0.1:7799", ServerID: "server", RoomID: room, Name: "小甲", Secret: secret, MemberID: uid}
}

func config(t *testing.T, a profile.Account) Config {
	return Config{Version: "initial-version", Name: "项目助手", Root: t.TempDir(), Thread: branch, Source: original, Mode: "managed", Managed: true,
		Project: "室内测试", Responsibility: "核对本机绑定", People: []Person{{UID: a.MemberID, Name: a.Name}}}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func legacy(t *testing.T, s *Store, a profile.Account, mode string) (string, []byte) {
	t.Helper()
	c := config(t, a)
	b := map[string]any{"name": c.Name, "thread": original, "project": c.Project, "root": c.Root, "exe": "", "remember": true}
	if mode != "" {
		b["sessionMode"] = mode
	}
	encode := func(data any) []byte {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		out, err := protection.Seal(raw)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	address := "127.0.0.1:7799"
	info := map[string]any{"op": "join", "secret": a.Secret, "address": address, "name": a.Name}
	old := encode(map[string]any{"v": 1, "account": info, "binding": b, "people": c.People,
		"pending": map[string]any{"replyTo": "previous", "clientId": "old-input", "deadline": time.Now().Add(time.Minute).UnixMilli()}})
	dir, err := s.folder(a)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "codex-resume.dat")
	write(t, path, old)
	info["key"], info["roomId"] = a.Key, a.RoomID
	write(t, filepath.Join(s.dir, "memberships.dat"), encode(map[string]any{"accounts": []any{info}}))
	return path, old
}

func TestLegacyForkIsNeverRetriedAfterUnknownResult(t *testing.T) {
	s := Open(t.TempDir())
	a := account(t, "one", "1234567890")
	path, old := legacy(t, s, a, "")
	c, err := s.Legacy(a)
	if err != nil || c == nil || c.Managed || c.Source != original || c.Thread != original || c.LegacyReview == nil || c.People[0].UID != a.MemberID {
		t.Fatalf("legacy record was not isolated as a fork source: %v", err)
	}
	f := Fork{Source: original, RequestID: "one-fork", Config: *c}
	if err = s.Save(a, State{Fork: &f}); err != nil {
		t.Fatal(err)
	}
	reopened := Open(s.dir)
	if oldConfig, err := reopened.Legacy(a); err != nil || oldConfig != nil {
		t.Fatal("old private thread became available again")
	}
	if err = reopened.Save(a, State{Fork: &f}); !errors.Is(err, ErrForkPending) {
		t.Fatal("repeated fork accepted")
	}
	f.RequestID = "retry"
	if err = reopened.Save(a, State{Fork: &f}); !errors.Is(err, ErrForkPending) {
		t.Fatal("different fork accepted while result unknown")
	}

	managed := *c
	managed.Mode, managed.Managed, managed.Thread = "managed", true, branch
	// Deny replacement while allowing the store to read the original intent.
	target, err := windows.UTF16PtrFromString(filepath.Join(filepath.Dir(path), filename))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(target, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	saveErr := s.Save(a, State{Config: &managed})
	windows.CloseHandle(handle)
	if saveErr == nil {
		t.Fatal("locked checkpoint unexpectedly replaced")
	}
	recovered, err := Open(s.dir).Load(a)
	if err != nil || recovered.Config != nil || recovered.Fork == nil || recovered.Fork.RequestID != "one-fork" || len(recovered.Pending) != 0 {
		t.Fatalf("failed save erased the fork intent: %v", err)
	}
	recovered.Fork.Thread = branch
	if err = s.Save(a, recovered); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(a, State{Config: &managed}); err != nil {
		t.Fatal(err)
	}
	got, err := Open(s.dir).Load(a)
	if err != nil || got.Fork != nil || got.Config == nil || got.Config.Thread != branch || got.Config.LegacyReview == nil || got.Config.LegacyReview.ReplyTo != "previous" || len(got.Pending) != 0 || !bytes.Equal(read(t, path), old) {
		t.Fatalf("original changed or managed branch unavailable: %v", err)
	}
}

func TestLegacyManagedAndRevocation(t *testing.T) {
	s := Open(t.TempDir())
	a := account(t, "one", "1234567890")
	path, old := legacy(t, s, a, "managed")
	mismatch := a
	mismatch.RoomID = "1234567891"
	if _, err := s.Legacy(mismatch); err == nil {
		t.Fatal("accepted old account for a different room")
	}
	mismatch = account(t, a.Key, a.RoomID)
	if _, err := s.Legacy(mismatch); err == nil {
		t.Fatal("same name acquired different identity")
	}
	c, err := s.Legacy(a)
	if err != nil || c == nil || !c.Managed || c.Thread != original || c.Source != "" {
		t.Fatalf("managed legacy thread would be forked: %v", err)
	}
	if err = s.Save(a, State{Config: c}); err != nil {
		t.Fatal(err)
	}
	a.Left = true
	if got, err := s.Load(a); err != nil || got.Config != nil {
		t.Fatal("left account loaded a binding")
	}
	if err = s.Clear(a); err != nil {
		t.Fatal(err)
	}
	a.Left = false
	if err = s.Save(a, State{Config: c}); err == nil {
		t.Fatal("stale task restored a revoked version")
	}
	if got, err := Open(s.dir).Legacy(a); err != nil || got != nil {
		t.Fatal("withdrawn legacy binding returned")
	}
	if !bytes.Equal(read(t, path), old) {
		t.Fatal("legacy record modified")
	}
}

func TestPendingCheckpointAndIdentityScope(t *testing.T) {
	s := Open(t.TempDir())
	a := account(t, "first", "1234567890")
	b := account(t, "second", "1234567891")
	c, d := config(t, a), config(t, b)
	d.Thread = "01020304-1234-5678-9012-000000000003"
	if err := s.Save(a, State{Config: &c}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(b, State{Config: &d}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	p := Pending{Version: c.Version, Kind: "reply", ThreadID: c.Thread, ClientID: "input", RequestID: "wake-first",
		StartedAt: now, Deadline: now.Add(time.Minute), Messages: json.RawMessage(`[{"id":"first","text":"私密任务正文"}]`)}
	checkpoint := func(p Pending) error { return s.Save(a, State{Config: &c, Pending: []Pending{p}}) }
	if err := checkpoint(p); err != nil {
		t.Fatal(err)
	}
	p.TurnID = "turn-1"
	if err := checkpoint(p); err != nil {
		t.Fatal(err)
	}
	p.Attempted = true
	p.Files = []string{"1234567890123456789012"}
	if err := checkpoint(p); err != nil {
		t.Fatal(err)
	}
	loaded, err := Open(s.dir).Load(a)
	if err != nil || len(loaded.Pending) != 1 || !loaded.Pending[0].Attempted || loaded.Pending[0].TurnID != p.TurnID ||
		!loaded.Pending[0].Deadline.Equal(p.Deadline) || !bytes.Equal(loaded.Pending[0].Messages, p.Messages) {
		t.Fatalf("lost pending task: %v", err)
	}
	for _, change := range []func(*Pending){
		func(bad *Pending) { bad.Attempted = false },
		func(bad *Pending) { bad.RequestID = "wake-unrelated" },
		func(bad *Pending) { bad.ThreadID = original },
		func(bad *Pending) { bad.TurnID = "turn-2" },
		func(bad *Pending) { bad.Version = "revoked" },
		func(bad *Pending) { bad.Files = []string{"../../other"} },
	} {
		bad := p
		change(&bad)
		if checkpoint(bad) == nil {
			t.Fatal("accepted an invalid pending transition")
		}
	}
	first := filepath.Join(s.dir, "groups", a.Key, filename)
	second := filepath.Join(s.dir, "groups", b.Key, filename)
	raw := read(t, first)
	for _, text := range []string{c.Root, c.Thread, c.Name, p.ClientID, "私密任务正文", a.MemberID} {
		if bytes.Contains(raw, []byte(text)) {
			t.Fatal("plaintext in assistant checkpoint")
		}
	}
	for _, bad := range [][]byte{read(t, second), []byte("damaged")} {
		write(t, first, bad)
		if _, err := s.Load(a); err == nil {
			t.Fatal("unrelated or damaged record accepted")
		}
		if _, err := s.Legacy(a); err == nil {
			t.Fatal("invalid new record allowed legacy fallback")
		}
		if got, err := s.Load(b); err != nil || got.Config == nil || got.Config.Thread != d.Thread {
			t.Fatal("damage affected another room")
		}
	}
}
