package client

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDesktopWorkerClaimAndSubmit(t *testing.T) {
	db := fixture(t)
	origin, _ := serve(t, db, "")
	ctx := t.Context()
	c, _, err := Create(ctx, origin, "开发", "资料整理")
	if err != nil {
		t.Fatal(err)
	}
	s := follow(t, c, "")
	s.online(t, "0")
	const device = "22222222-2222-4222-8222-222222222222"
	heartbeat := map[string]any{"device": device, "available": true}
	_, err = c.Worker(ctx, "send", encode(heartbeat))
	checkCode(t, err, "invalid")
	_, err = c.Call(ctx, "worker.heartbeat", encode(heartbeat))
	checkCode(t, err, "invalid")
	_, err = c.Worker(ctx, "worker.heartbeat", encode(map[string]any{"available": true}))
	checkCode(t, err, "invalid")
	var post struct{ ID string }
	if json.Unmarshal(call(t, c, "send", map[string]string{"text": "仅供摘要", "requestId": "private-job-000001"}), &post) != nil || post.ID == "" {
		t.Fatal("missing message")
	}
	call(t, c, "summary.request", nil)
	run := func(op string, data any) json.RawMessage {
		t.Helper()
		raw, err := c.Worker(ctx, op, encode(data))
		if err != nil {
			t.Fatal(op, err)
		}
		return raw
	}
	claim := func() map[string]any {
		t.Helper()
		var offer struct{ Offer, Lease string }
		if json.Unmarshal(run("worker.heartbeat", heartbeat), &offer) != nil || offer.Lease == "" {
			t.Fatal("no work")
		}
		key := map[string]any{"device": device, "id": offer.Offer, "lease": offer.Lease}
		var batch struct{ Messages []struct{ ID string } }
		if json.Unmarshal(run("job.claim", key), &batch) != nil || len(batch.Messages) != 1 || batch.Messages[0].ID != post.ID {
			t.Fatal("wrong batch")
		}
		return key
	}
	old := claim()
	run("job.renew", old)
	run("worker.heartbeat", map[string]any{"device": device, "available": false})
	key := claim()
	if old["lease"] == key["lease"] {
		t.Fatal("withdrawal retained lease")
	}
	_, err = c.Worker(ctx, "job.renew", encode(old))
	checkCode(t, err, "conflict")
	var notes []any
	for range 12 {
		notes = append(notes, map[string]any{"text": strings.Repeat("甲", 3600), "sourceIds": []string{post.ID}})
	}
	key["result"] = map[string]any{"batchNotes": notes, "currentSummary": map[string]any{"progress": []any{}, "actions": []any{}, "openQuestions": []any{}}, "fileRefs": []string{}, "knowledgeCandidates": []any{}}
	for range 2 {
		var receipt struct{ Version int }
		if json.Unmarshal(run("job.complete", key), &receipt) != nil || receipt.Version != 1 {
			t.Fatal("summary receipt changed")
		}
	}
	var page struct{ Messages []json.RawMessage }
	if json.Unmarshal(call(t, c, "poll", nil), &page) != nil || len(page.Messages) != 1 {
		t.Fatal("summary unexpectedly posted to chat")
	}
	call(t, c, "leave", nil)
	s.finish(t, "")
}
