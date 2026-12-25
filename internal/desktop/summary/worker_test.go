package summary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const device = "aaaaaaaa-0000-0000-0000-111111111111"

type simulated struct {
	probes, active, peak atomic.Int32
	reject               bool
	gate                 chan struct{}
	running              chan string
}

func (s *simulated) check(context.Context) error {
	s.probes.Add(1)
	if s.reject {
		return errEnvironment
	}
	return nil
}

func (s *simulated) execute(ctx context.Context, in batch) (json.RawMessage, error) {
	n := s.active.Add(1)
	defer s.active.Add(-1)
	if n > s.peak.Load() {
		s.peak.Store(n)
	}
	s.running <- in.Messages[0].Text
	select {
	case <-s.gate:
		return json.RawMessage(answer), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type fakePeer struct {
	group                                                     string
	stopping                                                  bool
	advertised, completed, renewed, claimed, released, failed atomic.Int32
}

func (s *fakePeer) Worker(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
	var d struct {
		Device, ID, Lease string
		Available         bool
		Result            json.RawMessage
	}
	if json.Unmarshal(raw, &d) != nil || d.Device != device {
		return nil, errData
	}
	if op == "worker.heartbeat" {
		if !d.Available {
			s.released.Add(1)
			return json.RawMessage(`{}`), nil
		}
		s.advertised.Add(1)
		if s.claimed.Load() != 0 {
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{"offer":"job","lease":"lease"}`), nil
	}
	if d.ID != "job" || d.Lease != "lease" {
		return nil, errData
	}
	switch op {
	case "job.claim":
		s.claimed.Add(1)
		data := synthetic()
		data.Messages[0].Text = s.group
		return json.Marshal(map[string]any{"id": "job", "lease": "lease", "messages": data.Messages})
	case "job.renew":
		s.renewed.Add(1)
		if s.stopping {
			return nil, errData
		}
	case "job.complete":
		if string(d.Result) != answer {
			return nil, errData
		}
		s.completed.Add(1)
	case "job.fail":
		s.failed.Add(1)
	default:
		panic("unexpected transport operation: " + op)
	}
	return json.RawMessage(`true`), nil
}

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	until := time.Now().Add(4 * time.Second)
	for !check() {
		if time.Now().After(until) {
			t.Fatal("timeout waiting for summary state")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func engine() *simulated {
	return &simulated{running: make(chan string, 4), gate: make(chan struct{}, 4)}
}

func TestSingleDeviceSchedulingAndRevocation(t *testing.T) {
	e := engine()
	a, b := &fakePeer{group: "a"}, &fakePeer{group: "b"}
	w := start(device, e, nil, 10*time.Millisecond, 10*time.Millisecond)
	defer w.Close()
	if w.Status() != (Status{Detail: "未启用"}) {
		t.Fatal("unexpected initial consent state")
	}
	w.Online("a", a)
	w.Online("b", b)
	time.Sleep(35 * time.Millisecond)
	if e.probes.Load() != 0 || a.advertised.Load()+b.advertised.Load() != 0 {
		t.Fatal("work before consent")
	}
	w.Set(true)
	eventually(t, func() bool { return len(e.running) == 1 && a.renewed.Load() > 0 })
	if <-e.running != "a" || b.advertised.Load() != 0 || !w.Status().Busy {
		t.Fatal("overlapping reservations")
	}
	e.gate <- struct{}{}
	eventually(t, func() bool { return len(e.running) == 1 && b.renewed.Load() > 0 })
	if <-e.running != "b" || a.completed.Load() != 1 || a.released.Load() == 0 || e.peak.Load() != 1 {
		t.Fatal("device slot not transferred")
	}
	w.Offline("b")
	eventually(t, func() bool { return b.released.Load() != 0 && !w.Status().Busy })
	if b.completed.Load() != 0 || b.failed.Load() != 0 {
		t.Fatal("offline device posted a result")
	}
}

func TestPauseCloseAndLeaseLoss(t *testing.T) {
	for _, action := range []string{"pause", "close", "lost"} {
		t.Run(action, func(t *testing.T) {
			e := engine()
			p := &fakePeer{group: "a", stopping: action == "lost"}
			w := start(device, e, nil, 10*time.Millisecond, 20*time.Millisecond)
			defer w.Close()
			w.Online("a", p)
			w.Set(true)
			eventually(t, func() bool { return len(e.running) == 1 })
			switch action {
			case "pause":
				w.Set(false)
			case "close":
				w.Close()
			}
			eventually(t, func() bool { return p.released.Load() > 0 && e.active.Load() == 0 && !w.Status().Busy })
			if p.completed.Load() != 0 || p.failed.Load() != 0 {
				t.Fatal("late result or failure after withdrawal")
			}
			if action == "pause" && w.Status().Enabled {
				t.Fatal("still enabled")
			}
		})
	}
}

func TestIsolationCheckFailureRefusesJobs(t *testing.T) {
	e := engine()
	e.reject = true
	p := &fakePeer{group: "a"}
	w := start(device, e, nil, 20*time.Millisecond, 20*time.Millisecond)
	defer w.Close()
	w.Set(true)
	time.Sleep(50 * time.Millisecond)
	if e.probes.Load() != 0 {
		t.Fatal("CLI probed without online groups")
	}
	w.Online("a", p)
	eventually(t, func() bool { return e.probes.Load() > 0 && w.Status().Detail == errEnvironment.Error() })
	time.Sleep(60 * time.Millisecond)
	if p.advertised.Load() != 0 || p.claimed.Load() != 0 || e.probes.Load() != 1 {
		t.Fatal("offered unverified executor")
	}
}

func TestBoundedInputAndOutputSources(t *testing.T) {
	claim := json.RawMessage(`{"id":"job","lease":"opaque","private":"omit-this","messages":[{"id":"m-1","text":"问题","from":"甲","ts":1,"uid":"omit-this","files":[{"id":"f1","name":"文档.md","data":"omit-this"}]}]}`)
	data, err := parseBatch(claim, offer{"job", "opaque"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(data)
	if bytes.Contains(encoded, []byte("omit-this")) || bytes.Contains(encoded, []byte("opaque")) {
		t.Fatal("private metadata exposed")
	}
	if _, err = parseBatch(claim, offer{"job", "other"}); err == nil {
		t.Fatal("wrong lease")
	}
	if err = validate(json.RawMessage(answer), data); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(answer, "m-1", "other", 1),
		strings.Replace(answer, `"fileRefs":[]`, `"fileRefs":["wrong"]`, 1),
		strings.Replace(answer, `"actions":[]`, `"actions":null`, 1),
		strings.Replace(answer, `"progress":[]`, `"progress":[],"send":"unauthorized"`, 1),
		strings.Replace(answer, "已确认", strings.Repeat("长", 4001), 1),
	} {
		if validate(json.RawMessage(bad), data) == nil {
			t.Fatal("invalid result accepted")
		}
	}
	data.Previous = &sections{Progress: []item{{Text: "旧结论", SourceIDs: []string{"old"}}}}
	inherited := strings.Replace(answer, `"progress":[]`, `"progress":[{"text":"继承","sourceIds":["old"]}]`, 1)
	if validate(json.RawMessage(inherited), data) != nil || validate(json.RawMessage(strings.Replace(answer, "m-1", "old", 1)), data) == nil {
		t.Fatal("inherited source used outside summary")
	}
}

func TestStaleTaskCleanup(t *testing.T) {
	r := &runner{base: t.TempDir()}
	dir := filepath.Join(r.base, "batch-"+strings.Repeat("A", 26))
	keep := filepath.Join(r.base, "batch-not-ours")
	for _, path := range []string{dir, keep} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.clean(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("abandoned work remains")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("unrelated directory removed", err)
	}
}
