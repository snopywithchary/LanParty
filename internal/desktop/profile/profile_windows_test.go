package profile

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/protection"
)

func sampleAccount(t *testing.T, key, room string) Account {
	t.Helper()
	secret, err := client.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	uid, err := client.MemberID(secret)
	if err != nil {
		t.Fatal(err)
	}
	return Account{Key: key, RoomID: room, ServerID: "test-server", Name: "本机成员" + key, Origin: "http://127.0.0.1:7799", MemberID: uid, Secret: secret, Title: "群名" + key, Draft: "独立草稿" + key}
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestProfileProtectedCheckpoints(t *testing.T) {
	dir := t.TempDir()
	store := Open(dir)
	state, err := store.Load()
	if err != nil || state.Device == "" || len(state.Accounts) != 0 {
		t.Fatalf("initial load: %v", err)
	}
	a, b := sampleAccount(t, "a", "1234567890"), sampleAccount(t, "b", "1234567890")
	b.ServerID, b.Origin = "second-server", "http://127.0.0.1:7800"
	a.Cursor, a.Unread, a.Mention, a.Muted = 45, 3, true, true
	b.Cursor = 120
	state.Accounts = []Account{a, b}
	state.Current, state.Silent, state.Preview = b.Key, true, true
	state.SummaryEnabled = true
	if err = store.Save(state); err != nil {
		t.Fatal(err)
	}
	raw := readTestFile(t, filepath.Join(dir, dataFile))
	for _, text := range []string{a.Name, a.Secret, a.Origin, a.MemberID, a.RoomID, a.Draft, b.Draft, state.Device} {
		if bytes.Contains(raw, []byte(text)) {
			t.Fatal("checkpoint contains plaintext")
		}
	}
	public, err := json.Marshal(state)
	if err != nil || bytes.Contains(public, []byte(a.Secret)) {
		t.Fatal("secret exposed in JSON")
	}
	restored, err := Open(dir).Load()
	if err != nil || !reflect.DeepEqual(restored, state) {
		t.Fatalf("checkpoint mismatch: %v", err)
	}

	state.Accounts[1].Left = true
	if err = store.Save(state); err != nil {
		t.Fatal(err)
	}
	restored, err = Open(dir).Load()
	if err != nil || restored.Current != a.Key || !restored.Accounts[1].Left || restored.Accounts[0] != a {
		t.Fatalf("leave not isolated: %v", err)
	}
}

func TestDamagedAccountAndStaleReplay(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	path := filepath.Join(dir, dataFile)
	a, b := sampleAccount(t, "a", "1234567890"), sampleAccount(t, "b", "1234567891")
	state := State{Accounts: []Account{a, b}, Device: "device", Current: a.Key}
	if err := s.Save(state); err != nil {
		t.Fatal(err)
	}
	previous := bytes.Split(readTestFile(t, path), []byte("\n"))
	state.Accounts[0].Left = true
	if err := s.Save(state); err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(readTestFile(t, path), []byte("\n"))
	for _, line := range [][]byte{[]byte("damaged!"), previous[1], nil, lines[2]} {
		lines[1] = line
		writeTestFile(t, path, bytes.Join(lines, []byte("\n")))
		got, err := s.Load()
		if err != nil || len(got.Warnings) == 0 || got.Current != b.Key || len(got.Accounts) != 1 || got.Accounts[0] != b {
			t.Fatalf("one damaged group blocked the other or restored a stale identity: %v", err)
		}
	}
}

func TestInvalidSaveLeavesExistingFile(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	path := filepath.Join(dir, dataFile)
	a := sampleAccount(t, "a", "1234567890")
	state := State{Accounts: []Account{a}, Device: "device", Current: a.Key}
	if err := s.Save(state); err != nil {
		t.Fatal(err)
	}
	raw := readTestFile(t, path)
	invalid := a
	invalid.MemberID = "wrong"
	lossy := a
	lossy.Draft = string([]byte{0xff}) // JSON replaces this, so read-back must fail.
	duplicate := a
	duplicate.Key = "b"
	for _, accounts := range [][]Account{{invalid}, {lossy}, {a, duplicate}} {
		state.Accounts = accounts
		if s.Save(state) == nil || !bytes.Equal(readTestFile(t, path), raw) {
			t.Fatal("failed save replaced a working file")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("temporary file was left behind")
	}

	state.Accounts = []Account{a}
	var future bytes.Buffer
	if err := encodeLine(&future, header{Version: version + 1, Device: "device", Batch: "batch"}); err != nil {
		t.Fatal(err)
	}
	for _, unknown := range [][]byte{future.Bytes(), []byte(`{"accounts":[]}`)} {
		writeTestFile(t, path, unknown)
		if _, err := s.Load(); err == nil {
			t.Fatal("unreadable or future file accepted")
		}
		if s.Save(state) == nil || !bytes.Equal(readTestFile(t, path), unknown) {
			t.Fatal("unreadable or future file overwritten")
		}
	}
}

func TestLegacyMigrationRequiresExplicitConfirmationAndSave(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	path := filepath.Join(dir, "memberships.dat")
	a, b := sampleAccount(t, "a", "1234567890"), sampleAccount(t, "b", "1234567891")
	b.Left = true
	old := func(a Account) map[string]any {
		return map[string]any{"key": a.Key, "secret": a.Secret, "roomId": a.RoomID, "name": a.Name, "title": a.Title, "address": "127.0.0.1:7799", "left": a.Left}
	}
	a.Draft, b.Draft = "", ""
	broken := old(a)
	broken["key"], broken["secret"] = "broken", "invalid"
	data, err := json.Marshal(map[string]any{"device": "legacy", "accounts": []any{old(a), broken, old(b)}, "current": a.Key})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, data)
	if _, err := s.Legacy(); err == nil {
		t.Fatal("plaintext legacy data accepted")
	}
	raw, err := protection.Seal(data)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, raw)
	state, err := s.Load()
	if err != nil || len(state.Accounts) != 0 {
		t.Fatalf("implicit migration: %v", err)
	}
	candidates, err := s.Legacy()
	if err != nil || len(candidates) != 2 || !candidates[1].Left || candidates[0].Origin != a.Origin {
		t.Fatalf("bad migration candidates: %v", err)
	}
	for _, tc := range [][3]string{{"broken", a.Origin, a.ServerID}, {a.Key, a.Origin, ""}, {a.Key, "http://127.0.0.1:7800", a.ServerID}} {
		if _, err := s.Migrate(&state, tc[0], tc[1], tc[2], a.RoomID); err == nil {
			t.Fatal("unverified or corrupt account accepted")
		}
	}
	candidate, err := s.Migrate(&state, a.Key, a.Origin, a.ServerID, a.RoomID)
	if err != nil || candidate != a || len(state.Accounts) != 0 {
		t.Fatalf("migration altered state: %v", err)
	}
	if _, err = os.Stat(filepath.Join(dir, dataFile)); !os.IsNotExist(err) {
		t.Fatal("preflight wrote a checkpoint")
	}
	state.Accounts = []Account{candidate}
	if _, err = s.Migrate(&state, b.Key, b.Origin, "reused-address", b.RoomID); err == nil {
		t.Fatal("address reuse accepted")
	}
	left, err := s.Migrate(&state, b.Key, b.Origin, b.ServerID, b.RoomID)
	if err != nil || left != b {
		t.Fatalf("lost legacy leave flag: %v", err)
	}
	state.Accounts = append(state.Accounts, left)
	state.Current = a.Key
	if err = s.Save(state); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir).Load()
	if err != nil || !reflect.DeepEqual(state, reopened) || !bytes.Equal(raw, readTestFile(t, path)) {
		t.Fatalf("migration changed source or identity: %v", err)
	}
	if _, err = s.Migrate(&reopened, b.Key, b.Origin, b.ServerID, b.RoomID); err == nil {
		t.Fatal("repeated migration resurrected an explicitly left group")
	}
}

// A reader may briefly hold the last checkpoint without FILE_SHARE_DELETE.
// The app still has to publish the already verified replacement.
func TestProfileTemporaryReader(t *testing.T) {
	dir := t.TempDir()
	store := Open(dir)
	a := sampleAccount(t, "a", "1234567890")
	state := State{Accounts: []Account{a}, Device: "device", Current: a.Key}
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(filepath.Join(dir, dataFile))
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	time.AfterFunc(120*time.Millisecond, func() { closed <- reader.Close() })
	state.Accounts[0].Draft = "第二版"
	state.Accounts[0].Cursor = 101
	err = store.Save(state)
	if closeErr := <-closed; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(dir).Load()
	if err != nil || !reflect.DeepEqual(got, state) {
		t.Fatalf("new checkpoint not recovered: %v", err)
	}
}
