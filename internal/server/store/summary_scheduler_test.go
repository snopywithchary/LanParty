package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

const (
	deviceA = "11111111-1111-4111-8111-111111111111"
	deviceB = "22222222-2222-4222-8222-222222222222"
)

type summaryFixture struct {
	t   *testing.T
	q   *Scheduler
	now time.Time
}

func summaryTest(t *testing.T) *summaryFixture {
	s := openTest(t, t.TempDir())
	f := &summaryFixture{t: t, now: time.Unix(1700000000, 0)}
	f.restart(s)
	return f
}

func (f *summaryFixture) restart(s *Store) {
	f.q = NewScheduler(s)
	f.q.now = func() time.Time { return f.now }
}

func (f *summaryFixture) seed(group string, n int, text string) {
	f.t.Helper()
	s := f.q.s
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		seq, err := latestSeq(tx, group)
		if err != nil {
			return err
		}
		for range n {
			seq++
			m := Message{Sender: Sender{GroupID: group, MemberID: "u", Role: "human"}, From: "成员", ID: fmt.Sprintf("%s-%d", group, seq), TS: f.now.UnixMilli(), Text: text, Seq: seq}
			if err = s.insert(tx, payload{Message: m}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *summaryFixture) tick(group string) {
	f.t.Helper()
	if err := f.q.Tick(f.t.Context(), group); err != nil {
		f.t.Fatal(err)
	}
}

func (f *summaryFixture) invoke(group, uid, action string, d any) (any, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.q.Call(f.t.Context(), group, uid, action, raw)
}

func (f *summaryFixture) call(group, uid, action string, d any) map[string]any {
	f.t.Helper()
	v, err := f.invoke(group, uid, action, d)
	if err != nil {
		f.t.Fatalf("%s: %v", action, err)
	}
	if v == true {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *summaryFixture) offer(group, uid, device string) map[string]any {
	f.t.Helper()
	o := f.call(group, uid, "worker.heartbeat", map[string]any{"device": device, "available": true})
	if o["offer"] == nil {
		return nil
	}
	return map[string]any{"id": o["offer"], "lease": o["lease"], "device": device}
}

func (f *summaryFixture) reject(group, uid, action string, d any, want error) {
	f.t.Helper()
	if _, err := f.invoke(group, uid, action, d); !errors.Is(err, want) {
		f.t.Fatalf("%s got %v, want %v", action, err, want)
	}
}

func summaryAnswer(source string) any {
	note := map[string]any{"text": "待核对结论", "sourceIds": []string{source}, "title": "候选条目"}
	return map[string]any{"batchNotes": []any{note}, "currentSummary": map[string]any{"progress": []any{note}, "openQuestions": []any{}, "actions": []any{}}, "knowledgeCandidates": []any{note}, "fileRefs": []string{}}
}

func TestSummaryAutomaticTriggers(t *testing.T) {
	f := summaryTest(t)
	f.seed("idle", 9, "普通消息")
	f.now = f.now.Add(10 * time.Minute)
	f.tick("idle")
	if f.call("idle", "u", "summary.get", nil)["job"] != nil {
		t.Fatal("too few idle messages")
	}
	f.seed("idle", 1, "第十条")
	f.tick("idle")
	f.now = f.now.Add(10*time.Minute - time.Millisecond)
	f.tick("idle")
	if f.call("idle", "u", "summary.get", nil)["job"] != nil {
		t.Fatal("not idle yet")
	}
	f.now = f.now.Add(time.Millisecond)
	f.tick("idle")
	f.seed("batch", 101, "普通消息")
	f.seed("budget", 9, strings.Repeat("消息", 2000))
	for group, end := range map[string]float64{"batch": 100, "budget": 8, "idle": 10} {
		f.tick(group)
		status := f.call(group, "u", "summary.get", nil)
		job, ok := status["job"].(map[string]any)
		if !ok || job["end"] != end || job["state"] != "排队中" {
			t.Fatalf("%s: %v", group, status)
		}
	}
	k := f.offer("batch", "u", deviceA)
	if got := f.offer("budget", "u", deviceA); got != nil {
		t.Fatal("offered two rooms to same device")
	}
	payload := f.call("batch", "u", "job.claim", k)
	if len(payload["messages"].([]any)) != 100 {
		t.Fatal("batch not frozen")
	}
	if f.offer("budget", "u", deviceA) != nil {
		t.Fatal("active lease did not occupy device")
	}
	k["result"] = summaryAnswer("batch-1")
	f.call("batch", "u", "job.complete", k)
	f.tick("batch")
	if job := f.call("batch", "u", "summary.get", nil)["job"].(map[string]any); job["end"] != float64(101) {
		t.Fatal("catchup tail missing")
	}
}

func TestSummaryWorkerExpiry(t *testing.T) {
	f := summaryTest(t)
	f.offer("g", "a", deviceA)
	f.now = f.now.Add(summaryLease)
	f.q.Expire(f.now)
	if len(f.q.workers) != 0 {
		t.Fatal("stale idle device")
	}
	f.seed("g", 1, "消息")
	f.call("g", "a", "summary.request", nil)
	key := f.offer("g", "a", deviceB)
	f.call("g", "a", "job.claim", key)
	f.now = f.now.Add(summaryLease - time.Second)
	f.call("g", "a", "job.renew", key)
	f.now = f.now.Add(2 * time.Second)
	f.q.Expire(f.now)
	f.call("g", "a", "job.fail", key)
	f.now = f.now.Add(24 * time.Hour)
	f.q.Expire(f.now)
	if len(f.q.workers) != 0 {
		t.Fatal("expired load history")
	}
}

func TestSummaryTimeoutAndDisconnect(t *testing.T) {
	f := summaryTest(t)
	f.seed("g", 1, "消息")
	f.call("g", "u", "summary.request", nil)
	a := f.offer("g", "u", deviceA)
	f.reject("g", "u", "job.renew", a, ErrConflict)
	f.reject("g", "u", "job.complete", a, ErrConflict)
	f.now = f.now.Add(summaryAck)
	b := f.offer("g", "v", deviceB)
	if b == nil || b["id"] != a["id"] || b["lease"] == a["lease"] {
		t.Fatal("expired ack was not reassigned")
	}
	f.reject("g", "u", "job.claim", a, ErrConflict)
	f.reject("g", "u", "job.claim", b, ErrConflict)
	f.call("g", "v", "job.claim", b)
	f.reject("g", "v", "job.claim", b, ErrConflict)
	f.now = f.now.Add(40 * time.Second)
	f.call("g", "v", "job.renew", b)
	f.now = f.now.Add(40 * time.Second)
	f.call("g", "v", "job.renew", b)
	f.q.Disconnect("g", "v")
	f.reject("g", "v", "job.complete", b, ErrConflict)
	c := f.offer("g", "u", deviceA)
	f.call("g", "u", "job.claim", c)
	f.now = f.now.Add(summaryLease)
	f.reject("g", "u", "job.complete", c, ErrConflict)
	d := f.offer("g", "v", deviceB)
	f.call("g", "v", "job.claim", d)
	f.call("g", "v", "job.fail", d)
	f.restart(f.q.s)
	if f.offer("g", "u", deviceA) != nil {
		t.Fatal("blocked job automatically retried")
	}
	j := f.call("g", "u", "summary.get", nil)["job"].(map[string]any)
	if j["state"] != "待处理" || j["failures"] != float64(3) {
		t.Fatalf("failure state: %v", j)
	}
	if err := f.q.Retry(t.Context(), "g"); err != nil {
		t.Fatal(err)
	}
	k := f.offer("g", "u", deviceA)
	f.call("g", "u", "job.claim", k)
	for range 9 {
		f.now = f.now.Add(30 * time.Second)
		f.call("g", "u", "job.renew", k)
	}
	f.now = f.now.Add(30 * time.Second)
	f.reject("g", "u", "job.renew", k, ErrConflict)
}

func TestSummaryCommitAndWatermark(t *testing.T) {
	f := summaryTest(t)
	ctx := t.Context()
	s := f.q.s
	f.seed("g", 1, "第一条")
	f.call("g", "u", "summary.request", nil)
	old := f.offer("g", "u", deviceA)
	f.call("g", "u", "job.claim", old)
	f.restart(s)
	f.reject("g", "u", "job.complete", old, ErrConflict)
	k := f.offer("g", "u", deviceA)
	if old["id"] != k["id"] || old["lease"] == k["lease"] {
		t.Fatal("restart did not replace lease")
	}
	f.seed("g", 1, "执行中提问")
	payload := f.call("g", "u", "job.claim", k)
	if len(payload["messages"].([]any)) != 1 {
		t.Fatal("late message included")
	}
	k["result"] = summaryAnswer("g-2")
	f.reject("g", "u", "job.complete", k, ErrInvalid)
	k["result"] = summaryAnswer("g-1")
	// Abort the final progress update after the revision and candidates were written.
	if err := s.db.Exec("CREATE TRIGGER stop_progress BEFORE UPDATE ON summary_state_rows BEGIN SELECT RAISE(ABORT, 'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.invoke("g", "u", "job.complete", k); err == nil {
		t.Fatal("ignored storage error")
	}
	if err := s.db.Exec("DROP TRIGGER stop_progress").Error; err != nil {
		t.Fatal(err)
	}
	for _, model := range []any{&knowledgeRow{}, &summaryRevisionRow{}} {
		var n int64
		if err := s.db.Model(model).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("partial write %T %d %v", model, n, err)
		}
	}
	for range 2 {
		if f.call("g", "u", "job.complete", k)["version"] != float64(1) {
			t.Fatal("receipt failed")
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = openTest(t, filepath.Dir(s.files))
		f.restart(s)
	}
	f.reject("g", "v", "job.complete", k, ErrConflict)
	f.reject("g", "u", "job.complete", old, ErrConflict)
	var n int64
	if err := s.db.Model(&knowledgeRow{}).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("candidate count %d %v", n, err)
	}
	if data, end, err := s.SummaryAt(ctx, "g", 2); err != nil || len(data) != 0 || end != 0 {
		t.Fatalf("future summary visible: %s %d %v", data, end, err)
	}
	if data, end, err := s.SummaryAt(ctx, "g", 3); err != nil || end != 1 || !bytes.Contains(data, []byte("g-1")) {
		t.Fatalf("summary missing %s %d %v", data, end, err)
	}
	status := f.call("g", "u", "summary.get", nil)
	raw, _ := json.Marshal(status)
	if bytes.Contains(raw, []byte(k["lease"].(string))) || status["pending"] != float64(1) || status["through"] != float64(1) {
		t.Fatalf("unexpected status: %s", raw)
	}
	f.call("g", "u", "summary.request", nil)
	next := f.offer("g", "u", deviceA)
	nextPayload := f.call("g", "u", "job.claim", next)
	if nextPayload["previous"] == nil {
		t.Fatal("missing previous summary")
	}
	f.call("g", "u", "job.complete", k)
	next["result"] = summaryAnswer("g-2")
	if f.call("g", "u", "job.complete", next)["version"] != float64(2) {
		t.Fatal("progress not continuous")
	}
}

func TestSummaryWorkerSelection(t *testing.T) {
	f := summaryTest(t)
	f.seed("first", 1, "第一群")
	f.seed("second", 1, "第二群")
	f.call("first", "a", "summary.request", nil)
	key := f.offer("first", "a", deviceA)
	f.reject("first", "a", "job.claim", map[string]any{"id": key["id"], "lease": key["lease"], "device": deviceB}, ErrConflict)
	f.reject("first", "b", "worker.heartbeat", map[string]any{"device": deviceA, "available": true}, ErrForbidden)
	f.call("first", "a", "job.claim", key)
	key["result"] = summaryAnswer("first-1")
	f.call("first", "a", "job.complete", key)
	f.offer("second", "a", deviceA)
	f.offer("second", "b", deviceB)
	f.call("second", "a", "summary.request", nil)
	if f.offer("second", "a", deviceA) != nil {
		t.Fatal("busier worker was preferred")
	}
	if f.offer("second", "b", deviceB) == nil {
		t.Fatal("idle worker was skipped")
	}
	f.call("second", "b", "worker.heartbeat", map[string]any{"device": deviceB, "available": false})
	if f.offer("second", "a", deviceA) == nil {
		t.Fatal("withdrawn reservation was not reassigned")
	}
}
