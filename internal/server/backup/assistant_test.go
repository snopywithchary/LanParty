package backup

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"tongpin.local/lan/internal/server/data"
	"tongpin.local/lan/internal/server/store"
)

func TestAssistantRoundTrip(t *testing.T) {
	ctx := t.Context()
	src, _, old := setup(t)
	withStore := func(path string, fn func(*store.Store)) {
		t.Helper()
		lock, err := data.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		db, err := store.Open(path, lock.Key)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		fn(db)
	}
	version := rand.Text()
	card := json.RawMessage(`[{"name":"甲助手","uid":"test-user-bot","role":"bot","by":"小甲"}]`)
	bot := old.Sender
	bot.Role = "bot"
	file := store.Attachment{ID: rand.Text(), Name: "合成.txt", Type: "text/plain", Data: []byte("恢复数据")}
	var q, answer store.Message
	withStore(src, func(db *store.Store) {
		var err error
		q, err = db.Send(ctx, store.Input{
			Sender: old.Sender, RequestID: rand.Text(), From: old.From, Text: "@甲助手 测试",
			Assistants: card, AssistantVersions: map[string]string{"test-user-bot": version},
		})
		if err != nil {
			t.Fatal(err)
		}
		in := store.Input{
			Sender: bot, RequestID: "wake-" + q.ID, From: "甲助手", By: old.From,
			Text: "测试回复", ReplyTo: q.ID, BotVersion: version, Files: []store.Attachment{file},
		}
		answer, err = db.Send(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		in.BotVersion = rand.Text()
		if got, err := db.Send(ctx, in); !errors.Is(err, store.ErrConflict) || got.ID != "" {
			t.Fatal("replayed receipt under another binding", err)
		}
	})
	parent := tempDir(t)
	copyPath, out := filepath.Join(parent, "copy"), filepath.Join(parent, "out")
	if _, err := Create(ctx, src, copyPath); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{manifest, database} {
		if bytes.Contains(read(t, filepath.Join(copyPath, name)), []byte(version)) {
			t.Fatal("plaintext version in backup", name)
		}
	}
	if _, err := Restore(ctx, copyPath, out); err != nil {
		t.Fatal(err)
	}
	withStore(out, func(db *store.Store) {
		prev, err := db.Receipt(ctx, old.Sender, old.RequestID)
		if err != nil || prev.ID != old.ID || prev.BotVersion != "" || prev.AssistantVersions != nil {
			t.Fatal("old message changed", err)
		}
		saved, err := db.FindMessage(ctx, old.GroupID, q.ID)
		if err != nil || !bytes.Equal(saved.Assistants, card) || saved.AssistantVersions["test-user-bot"] != version {
			t.Fatal("question snapshot changed", err)
		}
		got, err := db.Receipt(ctx, bot, answer.RequestID)
		if err != nil || got.ID != answer.ID || got.BotVersion != version || got.ReplyTo != q.ID {
			t.Fatal("lost reply receipt", err)
		}
		a, err := db.LoadAttachment(ctx, bot.GroupID, file.ID, store.UploadOwner(bot.MemberID, version))
		if err != nil || !bytes.Equal(a.Data, file.Data) {
			t.Fatal("lost reply attachment", err)
		}
		for _, owner := range []string{bot.MemberID, store.UploadOwner(bot.MemberID, rand.Text())} {
			if _, err := db.LoadAttachment(ctx, bot.GroupID, file.ID, owner); !errors.Is(err, store.ErrMissing) {
				t.Fatal("replayed attachment under wrong identity", err)
			}
		}
	})
}
