package binding

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/protection"
)

// Known member identifiers for the old desktop test keys (32 bytes of 1 and 2).
const (
	legacyOwner = "e5lzxx7laHyu7Qn2j5WEQfSWCYHNTnRiocnwp6f7Klw"
	legacyGuest = "SmteZmkHbSGpLIgV1jqjtJEs3abL90AUwSzO-LTBfhM"
)

func TestLegacyDesktopAndAssistantRecordsTogether(t *testing.T) {
	for _, allMembers := range []bool{false, true} {
		name := "offline-selected"
		if allMembers {
			name = "all-members"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			key := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
			address := "127.0.0.1:7799"
			secret := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
			renewal := strings.Repeat("a", 43) + "." + strings.Repeat("b", 22)
			seal := func(path string, data any) []byte {
				t.Helper()
				raw, err := json.Marshal(data)
				if err != nil {
					t.Fatal(err)
				}
				blob, err := protection.Seal(raw)
				if err != nil {
					t.Fatal(err)
				}
				write(t, path, blob)
				return blob
			}
			// The multigroup desktop stored a separate binding without the room number.
			membersPath := filepath.Join(dir, "memberships.dat")
			members := seal(membersPath, map[string]any{
				"current": key, "device": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "display": "小甲", "consent": false,
				"accounts": []any{map[string]any{"key": key, "roomId": "1234567890", "title": "迁移群", "name": "小甲",
					"address": address, "secret": secret, "renewal": renewal}},
			})
			people := []map[string]string{}
			if !allMembers {
				people = append(people, map[string]string{"uid": legacyGuest, "name": "小甲"})
			}
			exe := filepath.Join(dir, "tool with spaces", "codex.exe")
			oldPath := filepath.Join(dir, "groups", key, "codex-resume.dat")
			old := seal(oldPath, map[string]any{
				"v": 1, "title": "迁移群",
				"account": map[string]any{"op": "join", "address": address, "secret": secret, "name": "小甲", "renewal": renewal},
				"binding": map[string]any{"name": "项目助手", "root": dir, "exe": "\"" + exe + "\"", "thread": branch, "sessionMode": "managed",
					"project": "测试项目", "responsibility": "检查授权", "remember": true, "allMembers": allMembers},
				"people":  people,
				"pending": map[string]any{"replyTo": "earlier", "clientId": original, "started": 1700000000000, "deadline": 1700000300000, "turnId": "private-turn"},
			})

			profiles := profile.Open(dir)
			state, err := profiles.Load()
			if err != nil {
				t.Fatal(err)
			}
			a, err := profiles.Migrate(&state, key, "http://"+address, "verified-server", "1234567890")
			if err != nil || a.MemberID != legacyOwner || a.Secret != secret {
				t.Fatalf("old identity mismatch: %v", err)
			}
			state.Accounts = []profile.Account{a}
			state.Current = key
			if err = profiles.Save(state); err != nil {
				t.Fatal(err)
			}
			db := Open(dir)
			c, err := db.Legacy(a)
			if err != nil || c == nil || !c.Managed || c.Thread != branch || c.Exe != exe ||
				c.Project != "测试项目" || c.Responsibility != "检查授权" || c.LegacyReview == nil {
				t.Fatalf("legacy assistant shape mismatch: %v", err)
			}
			if c.AllMembers != allMembers || len(c.People) != len(people) ||
				(!allMembers && c.People[0] != (Person{UID: legacyGuest, Name: a.Name})) {
				t.Fatal("offline authorization changed or matched a nickname")
			}
			if err = db.Save(a, State{Config: c}); err != nil {
				t.Fatal(err)
			}
			got, err := Open(dir).Load(a)
			if err != nil || got.Config == nil || got.Fork != nil || len(got.Pending) != 0 ||
				got.Config.LegacyReview == nil || got.Config.LegacyReview.ClientID != original || got.Config.LegacyReview.ReplyTo != "earlier" {
				t.Fatalf("manual review lost or task promoted to replayable checkpoint: %v", err)
			}
			raw, err := protection.Open(read(t, filepath.Join(filepath.Dir(oldPath), filename)))
			if err != nil || bytes.Contains(raw, []byte(renewal)) || bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("private-turn")) {
				t.Fatal("old credentials or unverified task retained")
			}
			clear(raw)
			if err = db.Clear(a); err != nil {
				t.Fatal(err)
			}
			if c, err = Open(dir).Legacy(a); err != nil || c != nil {
				t.Fatal("offline disable resurrected the old assistant")
			}
			if !bytes.Equal(members, read(t, membersPath)) || !bytes.Equal(old, read(t, oldPath)) {
				t.Fatal("originals changed")
			}
		})
	}
}
