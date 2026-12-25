package store

import (
	"errors"
	"testing"
)

func TestRebuildRevokesLeaseAndRollsBackOnFailure(t *testing.T) {
	f := summaryTest(t)
	ctx, s := t.Context(), f.q.s
	g, err := s.CreateGroup(ctx, "重建测试", "u", "甲")
	if err != nil {
		t.Fatal(err)
	}
	f.seed(g.ID, 1, "初始版本")
	f.call(g.ID, "u", "summary.request", nil)
	first := f.offer(g.ID, "u", deviceA)
	f.call(g.ID, "u", "job.claim", first)
	first["result"] = summaryAnswer(g.ID + "-1")
	f.call(g.ID, "u", "job.complete", first)
	f.seed(g.ID, 1, "下一版")
	f.call(g.ID, "u", "summary.request", nil)
	inFlight := f.offer(g.ID, "u", deviceA)
	f.call(g.ID, "u", "job.claim", inFlight)
	// Fail exactly between dropping the revisions and saving the reset.
	if err = s.db.Exec("CREATE TRIGGER abort_rebuild BEFORE UPDATE ON summary_state_rows BEGIN SELECT RAISE(ABORT, 'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err = f.q.Rebuild(ctx, g.ID); err == nil {
		t.Fatal("ignored storage failure")
	}
	if err = s.db.Exec("DROP TRIGGER abort_rebuild").Error; err != nil {
		t.Fatal(err)
	}
	if state := f.call(g.ID, "u", "summary.get", nil); state["version"] != float64(1) || state["through"] != float64(1) {
		t.Fatal("failed reset lost history")
	}
	f.call(g.ID, "u", "job.renew", inFlight)
	if err = f.q.Rebuild(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	f.reject(g.ID, "u", "job.complete", inFlight, ErrConflict)
	if state := f.call(g.ID, "u", "summary.get", nil); state["version"] != float64(0) || state["through"] != float64(0) || state["job"] != nil {
		t.Fatal("did not reset progress")
	}
	next := f.offer(g.ID, "u", deviceA)
	if next == nil || next["id"] == inFlight["id"] {
		t.Fatal("old batch still active")
	}
	batch := f.call(g.ID, "u", "job.claim", next)
	if len(batch["messages"].([]any)) != 2 {
		t.Fatal("rebuild skipped original messages")
	}
	if err = s.EndGroup(ctx, g.ID, "u"); err != nil {
		t.Fatal(err)
	}
	if err = f.q.Rebuild(ctx, g.ID); !errors.Is(err, ErrEnded) {
		t.Fatalf("ended group modified: %v", err)
	}
}
