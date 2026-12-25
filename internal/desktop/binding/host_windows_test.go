package binding

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/protection"
)

func TestConfirmedSingleHostIdentityAndBinding(t *testing.T) {
	dir := t.TempDir()
	host := filepath.Join(dir, "codex-resume.dat")
	secret := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	doc := map[string]any{
		"v": 1, "title": "原单群",
		"account": map[string]any{"op": "host", "ref": "private-group-ref", "name": "小甲", "secret": secret},
		"binding": map[string]any{"name": "助手", "remember": true, "allMembers": true, "thread": original, "root": dir},
		"people":  []any{}, "pending": map[string]any{"replyTo": "question-1", "clientId": branch, "invite": "never-replay"},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	protected, err := protection.Seal(raw)
	if err != nil {
		t.Fatal(err)
	}
	write(t, host, protected)
	profiles := profile.Open(dir)
	candidates, err := profiles.Legacy()
	if err != nil || len(candidates) != 1 || candidates[0].RoomID != "" || candidates[0].Origin != "" {
		t.Fatal("old host was not offered for manual verification", err)
	}
	shown, _ := json.Marshal(candidates)
	if bytes.Contains(shown, []byte(secret)) || bytes.Contains(shown, []byte("private-group-ref")) {
		t.Fatal("private identity in recovery prompt")
	}
	key := candidates[0].Key
	var state profile.State
	prepare := func(k, server string) (profile.Account, error) {
		return profiles.Migrate(&state, k, "http://127.0.0.1:7799", server, "9876543210")
	}
	if _, err = prepare(key, ""); err == nil {
		t.Fatal("unconfirmed server accepted")
	}
	if _, err = prepare(profile.HostKey("different"), "server"); err == nil {
		t.Fatal("different source accepted")
	}
	a, err := prepare(key, "server")
	if err != nil || a.MemberID != legacyOwner || a.Secret != secret || len(state.Accounts) != 0 {
		t.Fatal("host identity changed or saved before verification", err)
	}
	_, cfg, err := Open(dir).Export(a)
	if err != nil || cfg == nil || cfg.Source != original || cfg.Managed || cfg.LegacyReview == nil || cfg.LegacyReview.ReplyTo != "question-1" {
		t.Fatal("host binding not recovered safely", err)
	}
	copies, _ := filepath.Glob(host + ".*.pre-v2")
	if len(copies) != 1 || !bytes.Equal(read(t, copies[0]), protected) || !bytes.Equal(read(t, host), protected) {
		t.Fatal("missing source or protected backup")
	}
	if _, err = os.Stat(filepath.Join(dir, "memberships.dat")); !os.IsNotExist(err) {
		t.Fatal("unexpected multigroup identity")
	}
	state.Accounts = []profile.Account{a}
	if _, err = prepare(key, "server"); err == nil {
		t.Fatal("restored twice")
	}
	a.Key = profile.HostKey("different")
	if _, err = Open(dir).Legacy(a); err == nil {
		t.Fatal("accepted a different group source")
	}
}
