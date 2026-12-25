package store_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/store"
	"tongpin.local/lan/internal/desktop/wake"
)

func TestDurableQueueAndSnapshots(t *testing.T) {
	dir, a, c := fixture(t)
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := db.Slot(a, c.ID)
	st := binding.State{Config: &c}
	if err = s.Save(a, st); err != nil {
		t.Fatal(err)
	}
	one := wake.Message{ID: "local1", Role: "local", Text: "secret input", Files: []wake.File{{ID: "img", Name: "one.png"}}}
	two := wake.Message{ID: "remote", Role: "human", Text: "@采集助手 求助"}
	data := bytes.Repeat([]byte{1, 2, 3}, 1<<20)
	if err = s.SaveQueue([]wake.Message{two, one}, true, []wake.Blob{{Message: one.ID, ID: "img", Data: data}}); err != nil {
		t.Fatal(err)
	}
	clear(data)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = db.Slot(a, c.ID)
	ms, paused, err := s.LoadQueue()
	if err != nil || len(ms) != 2 || !paused || ms[1].Text != one.Text {
		t.Fatal(ms, paused, err)
	}
	if v, err := s.Attachment(one.ID, "img"); err != nil || len(v) != 3<<20 || v[0] != 1 || v[len(v)-1] != 3 {
		t.Fatal("snapshot", len(v), err)
	}
	msgs, _ := json.Marshal([]wake.Message{one})
	p := binding.Pending{Version: c.Version, Kind: "local", ThreadID: c.Thread, ClientID: "turn1", StartedAt: time.Now(), RequestID: "wake-" + one.ID, Messages: msgs}
	st.Pending = []binding.Pending{p}
	if err = s.Save(a, st); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveQueue(ms, false, nil); err != nil {
		t.Fatal(err)
	}
	ms, paused, err = s.LoadQueue()
	if err != nil || len(ms) != 1 || ms[0].ID != two.ID || paused {
		t.Fatal("duplicate after dispatch", ms, err)
	}
	if v, err := s.Load(a); err != nil || len(v.Pending) != 1 || v.Pending[0].ClientID != "turn1" {
		t.Fatal(v, err)
	}
	st.Pending = nil
	if err = s.Save(a, st); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Attachment(one.ID, "img"); err == nil {
		t.Fatal("stale attachment")
	}
	if seen, err := s.Handled(one.ID); err != nil || !seen {
		t.Fatal("lost dedupe marker", err)
	}
	if err = s.SaveQueue(nil, false, nil); err != nil {
		t.Fatal(err)
	}
	if ms, _, err = s.LoadQueue(); err != nil || len(ms) > 0 {
		t.Fatal("cancel", ms, err)
	}
}

func TestRejectedInputAndFailureRecord(t *testing.T) {
	dir, a, c := fixture(t)
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Slot(a, "")
	st := binding.State{Config: &c}
	if err = s.Save(a, st); err != nil {
		t.Fatal(err)
	}
	msg := wake.Message{ID: "retry", Role: "local", Text: "正文"}
	if err = s.SaveQueue([]wake.Message{msg}, false, []wake.Blob{{Message: msg.ID, ID: "file", Data: []byte("存档")}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]wake.Message{msg})
	p := binding.Pending{Kind: "local", Version: c.Version, ThreadID: c.Thread, StartedAt: time.Now(), ClientID: "quota", RequestID: "wake-retry", Messages: raw}
	st.Pending = []binding.Pending{p}
	if err = s.Save(a, st); err != nil {
		t.Fatal(err)
	}
	if err = s.Rejected(a, p); err != nil {
		t.Fatal(err)
	}
	if list, paused, err := s.LoadQueue(); err != nil || !paused || len(list) != 1 || list[0].ID != msg.ID {
		t.Fatal("lost refused input", list, paused, err)
	}
	if data, err := s.Attachment(msg.ID, "file"); err != nil || string(data) != "存档" {
		t.Fatal("lost snapshot", err)
	}
	p.TurnID = "now-running"
	st.Pending = []binding.Pending{p}
	if err = s.Save(a, st); err != nil {
		t.Fatal(err)
	}
	if err = s.Rejected(a, p); err == nil {
		t.Fatal("requeued accepted input")
	}
	st.Pending = nil
	if err = s.Save(a, st); err != nil {
		t.Fatal(err)
	}
	if err = s.Failed(msg.ID, "任务中断"); err != nil {
		t.Fatal(err)
	}
	if failures, err := s.Failures(); err != nil || len(failures) != 1 || failures[0] != "任务中断" {
		t.Fatal(failures, err)
	}
	if err = s.ClearFailures(); err != nil {
		t.Fatal(err)
	}
	if seen, err := s.Handled(msg.ID); err != nil || !seen {
		t.Fatal("clearing reason removed deduplication", err)
	}
}
