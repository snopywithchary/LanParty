package store_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"tongpin.local/lan/internal/desktop/protection"
	"tongpin.local/lan/internal/protocol"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/store"
)

func fixture(t *testing.T) (string, profile.Account, binding.Config) {
	t.Helper()
	secret, err := client.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	member, err := client.MemberID(secret)
	if err != nil {
		t.Fatal(err)
	}
	a := profile.Account{Key: "key", RoomID: "1234567890", ServerID: "server", MemberID: member, Name: "甲", Secret: secret}
	cfg := binding.Config{Version: rand.Text(), Name: "采集助手", AllMembers: true, Root: t.TempDir(), Mode: "managed", Managed: true, Thread: "01020304-1234-5678-9012-000000000002"}
	return t.TempDir(), a, cfg
}

func TestMigrateAndReopenTwoAssistants(t *testing.T) {
	dir, a, cfg := fixture(t)
	old := binding.Open(dir)
	if err := old.Save(a, binding.State{Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ids, err := db.Assistants(a)
	if err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	first := db.Slot(a, ids[0])
	v, err := first.Load(a)
	if err != nil || v.Config.Thread != cfg.Thread || v.Config.Version != cfg.Version {
		t.Fatal(v, err)
	}
	cfg.ID = protocol.NewAssistantID()
	cfg.Name = "测试助手"
	cfg.Version = rand.Text()
	cfg.Thread = "01020304-1234-5678-9012-000000000003"
	if err := db.Slot(a, cfg.ID).Save(a, binding.State{Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	if ids, err = db.Assistants(a); err != nil || len(ids) != 2 {
		t.Fatal(ids, err)
	}
	if err = first.Clear(a); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ids, err = db.Assistants(a)
	if err != nil || len(ids) != 1 || ids[0] != cfg.ID {
		t.Fatal("deleted assistant revived", ids, err)
	}
	other := a
	other.RoomID = "9990009990"
	if _, err = db.Slot(a, cfg.ID).Load(other); err == nil {
		t.Fatal("foreign binding")
	}
	if v, err = old.Load(a); err != nil || v.Config.Name != "采集助手" {
		t.Fatal("changed original", err)
	}
}

func TestLegacySettingsPreservePendingWarningAndSource(t *testing.T) {
	for _, mode := range []string{"managed", "fork"} {
		t.Run(mode, func(t *testing.T) {
			dir, a, cfg := fixture(t)
			a.Origin = "http://127.0.0.1:7799"
			path := filepath.Join(dir, "groups", a.Key, "codex-resume.dat")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			record := map[string]any{
				"v": 1, "account": map[string]any{"op": "join", "secret": a.Secret, "name": a.Name, "address": "127.0.0.1:7799", "roomId": a.RoomID},
				"binding": map[string]any{"name": cfg.Name, "root": cfg.Root, "thread": cfg.Thread, "remember": true, "allMembers": true, "sessionMode": mode},
				"people":  []any{}, "pending": map[string]any{"clientId": "old-operation", "replyTo": "original-question"},
			}
			raw, _ := json.Marshal(record)
			original, err := protection.Seal(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				db, e := store.Open(dir)
				if e != nil {
					t.Fatal(e)
				}
				ids, e := db.Assistants(a)
				if e != nil || len(ids) != 1 || ids[0] != "" {
					t.Fatal(ids, e)
				}
				v, e := db.Slot(a, "").Legacy(a)
				if e != nil || v == nil || v.LegacyReview == nil || v.LegacyReview.ReplyTo != "original-question" || v.Thread != cfg.Thread || v.Managed != (mode == "managed") || !v.Managed && v.Source != cfg.Thread {
					t.Fatal("lost legacy warning or ownership", e)
				}
				if i == 1 {
					if !v.Managed {
						v.Mode, v.Managed, v.Thread = "managed", true, "01020304-1234-5678-9012-000000000099"
					}
					if err = db.Slot(a, "").Save(a, binding.State{Config: v}); err != nil {
						t.Fatal(err)
					}
				}
				if err = db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			db, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			got, err := db.Slot(a, "").Load(a)
			if err != nil || len(got.Pending) != 0 || got.Config == nil || got.Config.LegacyReview == nil ||
				got.Config.LegacyReview.ClientID != "old-operation" || got.Config.LegacyReview.ReplyTo != "original-question" {
				t.Fatal("review references must outlive activation without scheduling a task", err)
			}
			backups, _ := filepath.Glob(path + ".*.pre-v2")
			if len(backups) != 1 {
				t.Fatal("expected exactly one migration backup")
			}
			for _, file := range []string{path, backups[0]} {
				content, e := os.ReadFile(file)
				if e != nil || !bytes.Equal(content, original) {
					t.Fatal("source or backup changed", e)
				}
			}
		})
	}
}

func TestUnreadableLegacySlotDoesNotHideOtherAssistants(t *testing.T) {
	dir, a, cfg := fixture(t)
	path := filepath.Join(dir, "groups", a.Key, "assistant.dat")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	corrupt := []byte("synthetic damaged legacy binding")
	if err := os.WriteFile(path, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if ids, e := db.Assistants(a); e == nil || len(ids) != 0 {
		t.Fatal("expected warning for bad legacy state", ids, e)
	}
	cfg.ID = protocol.NewAssistantID()
	if e := db.Slot(a, cfg.ID).Save(a, binding.State{Config: &cfg}); e != nil {
		t.Fatal(e)
	}
	ids, warning := db.Assistants(a)
	if warning == nil || len(ids) != 1 || ids[0] != cfg.ID {
		t.Fatal("independent assistant lost after migration error", ids, warning)
	}
	if b, e := os.ReadFile(path); e != nil || !bytes.Equal(b, corrupt) {
		t.Fatal("legacy source changed", e)
	}
	if state, e := db.Slot(a, cfg.ID).Load(a); e != nil || state.Config == nil || state.Config.Thread != cfg.Thread {
		t.Fatal("independent slot unreadable", e)
	}
}
