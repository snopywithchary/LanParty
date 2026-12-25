package store

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestWorkerLeaseRequiresDeviceAndMember(t *testing.T) {
	f := summaryTest(t)
	f.seed("g", 1, "原问题")
	f.call("g", "u", "summary.request", nil)
	f.reject("g", "u", "worker.heartbeat", map[string]any{"device": deviceA}, ErrInvalid)
	f.reject("g", "u", "worker.heartbeat", map[string]any{"device": "------------------------------------", "available": true}, ErrInvalid)
	key := f.offer("g", "u", deviceA)
	if key == nil {
		t.Fatal("no offer")
	}
	wrong := map[string]any{"id": key["id"], "lease": key["lease"], "device": deviceB}
	missing := map[string]any{"id": key["id"], "lease": key["lease"]}
	f.reject("g", "u", "job.fail", key, ErrConflict)
	for _, invalid := range []map[string]any{wrong, missing} {
		f.reject("g", "u", "job.claim", invalid, ErrConflict)
	}
	f.call("g", "u", "job.claim", key)
	for _, action := range []string{"job.renew", "job.fail", "job.complete"} {
		f.reject("g", "u", action, wrong, ErrConflict)
		f.reject("g", "u", action, missing, ErrConflict)
		f.reject("other", "u", action, key, ErrConflict)
		f.reject("g", "v", action, key, ErrConflict)
	}
	f.now = f.now.Add(40 * time.Second)
	f.call("g", "u", "job.renew", key)
	f.now = f.now.Add(10 * time.Second)
	f.q.Expire(f.now)
	f.reject("g", "v", "worker.heartbeat", map[string]any{"device": deviceA, "available": true}, ErrForbidden)
	key["result"] = summaryAnswer("g-1")
	f.call("g", "u", "job.complete", key)
	f.reject("g", "u", "job.complete", wrong, ErrConflict)
	f.reject("g", "u", "job.complete", missing, ErrConflict)
	if got := f.call("g", "u", "job.complete", key)["version"]; got != float64(1) {
		t.Fatal(got)
	}
}

func TestWorkerSingleSlotAcrossGroupsAndWithdrawal(t *testing.T) {
	f := summaryTest(t)
	for _, g := range []string{"a", "b"} {
		f.seed(g, 1, "需要整理")
		f.call(g, "user-"+g, "summary.request", nil)
	}
	type offer struct {
		room   string
		result any
		err    error
	}
	results := make(chan offer, 2)
	var wg sync.WaitGroup
	for _, g := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := f.invoke(g, "user-"+g, "worker.heartbeat", map[string]any{"device": deviceA, "available": true})
			results <- offer{g, v, err}
		}()
	}
	wg.Wait()
	close(results)
	var group string
	var key map[string]any
	for r := range results {
		if r.err != nil {
			t.Fatal(r.err)
		}
		if o, ok := r.result.(map[string]string); ok {
			if key != nil {
				t.Fatal("device was offered two jobs")
			}
			group = r.room
			key = map[string]any{"id": o["offer"], "lease": o["lease"], "device": deviceA}
		}
	}
	if key == nil {
		t.Fatal("no job offered")
	}
	user := "user-" + group
	f.call(group, user, "job.claim", key)
	f.call(group, user, "worker.heartbeat", map[string]any{"device": deviceA, "available": false})
	f.reject(group, user, "job.renew", key, ErrConflict)
	w := f.q.workers[deviceA]
	if w.busy || len(w.loads) != 1 || !w.cool.IsZero() {
		t.Fatal("withdrawal changed load history or fault state")
	}
	reassigned := f.offer(group, "other", deviceB)
	if reassigned == nil || reassigned["id"] != key["id"] || reassigned["lease"] == key["lease"] {
		t.Fatal("failed to reassign")
	}
	f.call(group, "other", "job.claim", reassigned)
	reassigned["result"] = summaryAnswer(group + "-1")
	f.call(group, "other", "job.complete", reassigned)
	key["result"] = summaryAnswer(group + "-1")
	if _, err := f.invoke(group, user, "job.complete", key); !errors.Is(err, ErrConflict) {
		t.Fatal("stale device overwrote committed revision")
	}
	other := "a"
	if group == other {
		other = "b"
	}
	if f.offer(other, "user-"+other, deviceA) == nil {
		t.Fatal("released slot still occupied")
	}
}
