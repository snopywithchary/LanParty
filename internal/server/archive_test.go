package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

func TestArchiveRequiresOnlineMembership(t *testing.T) {
	s, group := chatFixture(t)
	for _, action := range []string{
		"history.search", "history.facets", "history.progress", "history.locate", "context.get", "fileGet",
		"knowledge.search", "knowledge.review", "summary.get", "summary.request",
		"worker.heartbeat", "job.claim", "job.renew", "job.complete", "job.fail", "fileStart", "filePut", "fileDrop",
	} {
		_, err := s.dispatch(t.Context(), &protocol.Request{RoomID: group, MemberID: "outsider", Action: action, Data: json.RawMessage("{}")})
		if !errors.Is(err, errOffline) {
			t.Fatalf("%s: %v", action, err)
		}
	}
}

func TestArchiveConcurrentGroups(t *testing.T) {
	s, one := chatFixture(t)
	ctx := t.Context()
	call := func(group, action string, d any) (any, error) {
		raw, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		return s.dispatch(ctx, &protocol.Request{RoomID: group, MemberID: "owner", Action: action, Data: raw})
	}
	second, err := call("", "create", map[string]string{"title": "资料群", "name": "甲"})
	if err != nil {
		t.Fatal(err)
	}
	two := second.(map[string]string)["roomId"]
	start := make(chan struct{})
	// Exercise the same identity, request ID and filename in two groups.
	post := func(group string) error {
		<-start
		body := []byte("资料-" + group)
		up, err := call(group, "fileStart", map[string]any{"name": "资料.md", "size": len(body)})
		if err != nil {
			return err
		}
		id := up.(map[string]string)["id"]
		if _, err = call(group, "filePut", map[string]any{"id": id, "index": 0, "data": base64.RawURLEncoding.EncodeToString(body)}); err != nil {
			return err
		}
		if _, err = call(group, "send", map[string]any{"files": []string{id}, "requestId": "concurrent-same-token"}); err != nil {
			return err
		}
		if _, err = call(group, "summary.request", nil); err != nil {
			return err
		}
		res, err := call(group, "history.search", map[string]any{"q": string(body)})
		if err != nil {
			return err
		}
		raw, err := json.Marshal(res)
		if err != nil {
			return err
		}
		var page []struct {
			ID      string
			Files   []store.File
			Matches []struct {
				ID   string
				Line int
			}
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return err
		}
		if len(page) != 1 || len(page[0].Matches) != 1 || page[0].Matches[0].ID != id || page[0].Matches[0].Line != 1 {
			return fmt.Errorf("missing hit for %s", group)
		}
		_, err = call(group, "context.get", map[string]string{"id": page[0].ID})
		return err
	}
	done := make(chan error, 2)
	for _, group := range []string{one, two} {
		go func() { done <- post(group) }()
	}
	close(start)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	for group, other := range map[string]string{one: two, two: one} {
		idx, total := s.index.Progress(group)
		if idx != 1 || total != 1 {
			t.Fatal(idx, total)
		}
		cross, err := call(group, "history.search", map[string]string{"q": other})
		raw, _ := json.Marshal(cross)
		if err != nil || string(raw) != "[]" {
			t.Fatal("search crossed group boundary", err)
		}
	}
	s.tick(ctx, time.Now().Add(2*time.Minute))
	if _, n := s.index.Progress(one); n != 0 {
		t.Fatal("idle index retained")
	}
}
