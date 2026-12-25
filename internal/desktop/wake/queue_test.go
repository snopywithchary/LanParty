package wake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	self = Member{Role: "bot", Name: "采集助手", UID: "owner-bot", By: "小陈"}
	peer = Member{Role: "bot", Name: "sample-AI助手", UID: "lin-bot", By: "小林", Project: "DemoPanel", Responsibility: "显示"}
	user = Member{Role: "human", Name: "小周", UID: "zhou"}
	lin  = Member{Role: "human", Name: "小林", UID: "lin"}
)

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Name: self.Name, UID: self.UID, Allow: []string{user.UID, lin.UID},
		Members: func() []Member { return []Member{self, peer, user, lin} },
		Now:     func() time.Time { return time.Unix(1800000000, 0) },
		Run:     func(context.Context, []Message, *Invite) error { return nil },
	}
}

func question(id string, sender Member) Message {
	return Message{Kind: "message", ID: id, Text: "@采集助手 请说明进度", UID: sender.UID, Role: sender.Role, From: sender.Name, By: sender.By, TS: 1800000000000, Assistants: []Member{self, peer}}
}

func waitFor(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(4 * time.Second):
		t.Fatal("queue stalled")
	}
}

func finish(t *testing.T, q *Queue) {
	t.Helper()
	done := make(chan struct{})
	go func() { q.Wait(); close(done) }()
	waitFor(t, done)
	if q.Busy() {
		t.Fatal("queue still busy")
	}
}

func TestCancelIfIdleAtSessionSwitch(t *testing.T) {
	q := New(t.Context(), testConfig(t))
	q.Hold(true)
	if !q.Accept(question("first", user), true) || q.CancelIfIdle() {
		t.Fatal("switch discarded a newly queued question")
	}
	if !q.Accept(question("second", user), true) {
		t.Fatal("blocked switch should keep old queue live")
	}
	q.Hold(false)
	finish(t, q)
	if !q.CancelIfIdle() || q.Accept(question("late", user), true) {
		t.Fatal("old queue still accepting group work")
	}
	if err := q.Local(Message{ID: "local", Role: "local", Text: "late"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("old queue still accepting local work", err)
	}
}

func TestEligible(t *testing.T) {
	cfg := testConfig(t)
	check := func(m Message, want bool) {
		t.Helper()
		if got := Eligible(m, cfg, cfg.Members()); got != want {
			t.Fatalf("eligible=%v, want %v", got, want)
		}
	}
	m := question("1", user)
	check(m, true)
	for _, body := range []string{"@采集助手", "```\n@采集助手 你好\n```", "@采集助手 @显示助手", "（@采集助手）"} {
		m.Text = body
		check(m, true)
	}
	for _, body := range []string{"采集助手", "@采集助手A", "@采集助手请", "@采集助手.a", "name@采集助手", "a+@采集助手", "@@采集助手", "@采集助手 " + strings.Repeat("😀", 2000)} {
		m.Text = body
		check(m, false)
	}
	m = question("1", user)
	for _, offset := range []int64{-300001, -300000, 300000, 300001} {
		x := m
		x.TS += offset
		check(x, offset >= -300000 && offset <= 300000)
	}
	for _, mutate := range []func(*Message){
		func(m *Message) { m.ID = "" }, func(m *Message) { m.Kind = "join" }, func(m *Message) { m.Role = "admin" },
		func(m *Message) { m.UID = "replacement" }, func(m *Message) { m.UID = "" }, func(m *Message) { m.By = lin.Name },
		func(m *Message) { m.Assistants[0].UID = "different-bot" },
	} {
		m := question("1", user)
		mutate(&m)
		check(m, false)
	}
	check(question("mine", self), false)
	check(question("2", peer), true)
	cfg.Allow = []string{user.UID}
	check(question("2", peer), false)
	cfg.Allow = nil
	check(m, false)
	cfg.AllMembers = true
	check(m, true)
	check(question("mine", self), false)
	bad := question("3", peer)
	bad.By = user.Name
	check(bad, false)
	bad = question("4", peer)
	bad.UID = "zhou-bot"
	check(bad, false)
}

func TestLiveOnlyAndRollingLimit(t *testing.T) {
	cfg := testConfig(t)
	now := cfg.Now()
	cfg.Now = func() time.Time { return now }
	var runs, limited atomic.Int32
	cfg.Report = func(state, _ string) {
		if state == "rate" {
			limited.Add(1)
		}
	}
	cfg.Run = func(context.Context, []Message, *Invite) error { runs.Add(1); return nil }
	q := New(t.Context(), cfg)
	defer q.Cancel()
	m := question("1", user)
	fake := m
	fake.From = lin.Name
	if q.Accept(m, false) || q.Accept(fake, true) {
		t.Fatal("replay or spoofed name accepted")
	}
	for i := 1; i <= 6; i++ {
		from := user
		if i%2 == 0 {
			from = lin
		}
		m = question(fmt.Sprint(i), from)
		if !q.Accept(m, true) || q.Accept(m, true) {
			t.Fatal("unexpected deduplication", i)
		}
		finish(t, q)
	}
	now = now.Add(59999 * time.Millisecond)
	if q.Accept(question("7", user), true) {
		t.Fatal("seventh human message accepted")
	}
	if !q.Accept(question("8", peer), true) {
		t.Fatal("bot used human quota")
	}
	finish(t, q)
	now = now.Add(time.Millisecond)
	if q.Accept(question("7", user), true) || !q.Accept(question("9", user), true) {
		t.Fatal("rate boundary or duplicate rejected message")
	}
	finish(t, q)
	if runs.Load() != 8 || limited.Load() != 1 {
		t.Fatal(runs.Load(), limited.Load())
	}
}

func TestReconnectKeepsRollingMinute(t *testing.T) {
	cfg := testConfig(t)
	cfg.Rate = &RateLimit{}
	q := New(t.Context(), cfg)
	for i := range 6 {
		if !q.Accept(question(fmt.Sprint(i), user), true) {
			t.Fatal("early limit")
		}
	}
	finish(t, q)
	q.Cancel()
	q = New(t.Context(), cfg)
	defer q.Cancel()
	if q.Accept(question("7", lin), true) {
		t.Fatal("reconnecting bypassed limit")
	}
	if !q.Accept(question("8", peer), true) {
		t.Fatal("bot counted as human")
	}
	finish(t, q)
	now := cfg.Now().Add(time.Minute)
	cfg.Now = func() time.Time { return now }
	next := New(t.Context(), cfg)
	defer next.Cancel()
	if !next.Accept(question("9", user), true) {
		t.Fatal("stale minute not pruned")
	}
	finish(t, next)
}

func TestClassifyOnlyBacklog(t *testing.T) {
	for name, plan := range map[string][][]string{
		"valid":     {{"3"}, {"4", "2"}},
		"omitted":   {{"2", "3"}},
		"duplicate": {{"2", "3"}, {"2", "4"}},
		"unknown":   {{"2", "3", "x"}},
		"empty":     {{}, {"2", "3", "4"}},
		"failure":   nil,
		"split":     {{"2", "3", "4"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			started, release := make(chan struct{}), make(chan struct{})
			var groups int
			var ran []string
			cfg.Group = func(ctx context.Context, batch []Message) ([][]string, error) {
				groups++
				if len(batch) != 3 || batch[0].ID != "2" {
					t.Error("grouped first or invited question")
				}
				if _, ok := ctx.Deadline(); ok {
					t.Error("task must have no deadline")
				}
				if plan == nil {
					return nil, errors.New("no classification")
				}
				return plan, nil
			}
			cfg.Run = func(ctx context.Context, batch []Message, invite *Invite) error {
				if _, ok := ctx.Deadline(); ok {
					t.Error("task must have no deadline")
				}
				if batch[0].ID == "1" {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				if name == "split" && len(batch) > 1 {
					return ErrSplit
				}
				var ids string
				for _, m := range batch {
					ids += m.ID
				}
				if (ids == "5") != (invite != nil && invite.UID == peer.UID) {
					t.Error("wrong invitation", ids)
				}
				ran = append(ran, ids)
				return nil
			}
			q := New(t.Context(), cfg)
			defer q.Cancel()
			if !q.Accept(question("1", user), true) || !q.Busy() {
				t.Fatal("not immediately busy")
			}
			waitFor(t, started)
			for _, id := range []string{"2", "3", "4", "5", "6", "7"} {
				m := question(id, user)
				switch id {
				case "5":
					m.Text = "@采集助手 和小林一起讨论方案"
				case "6":
					m.Text = "@采集助手 @其他助手 核对"
				case "7":
					m = question(id, peer)
				}
				if !q.Accept(m, true) {
					t.Fatal("refused", id)
				}
			}
			close(release)
			finish(t, q)
			want := []string{"1", "2", "3", "4", "5", "6", "7"}
			if name == "valid" {
				want = []string{"1", "24", "3", "5", "6", "7"}
			}
			if groups != 1 || !slices.Equal(ran, want) {
				t.Fatal(groups, ran)
			}
		})
	}
}

func TestCancelAndIndependentQueues(t *testing.T) {
	cfg := testConfig(t)
	var count atomic.Int32
	started := make(chan struct{}, 2)
	cfg.Run = func(ctx context.Context, _ []Message, _ *Invite) error {
		count.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	a, b := New(t.Context(), cfg), New(t.Context(), cfg)
	defer a.Cancel()
	defer b.Cancel()
	for _, q := range []*Queue{a, b} {
		q.Accept(question("same", user), true)
		waitFor(t, started)
		q.Accept(question("pending", user), true)
	}
	a.Cancel()
	finish(t, a)
	if !b.Busy() || a.Accept(question("later", user), true) {
		t.Fatal("cancellation crossed bindings")
	}
	b.Cancel()
	finish(t, b)
	if count.Load() != 2 {
		t.Fatal("dispatched a cancelled request")
	}
}

func TestRecheckBeforeDispatch(t *testing.T) {
	cfg := testConfig(t)
	var offset atomic.Int64
	cfg.Now = func() time.Time { return time.UnixMilli(1800000000000 + offset.Load()) }
	var revoked atomic.Bool
	cfg.Authorized = func(m Message) bool { return m.UID != lin.UID || !revoked.Load() }
	started, release := make(chan struct{}), make(chan struct{})
	var ids []string
	cfg.Run = func(ctx context.Context, batch []Message, _ *Invite) error {
		id := batch[0].ID
		ids = append(ids, id)
		if id == "1" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return errors.New("posting outcome unknown")
		}
		return nil
	}
	q := New(t.Context(), cfg)
	defer q.Cancel()
	q.Accept(question("1", user), true)
	waitFor(t, started)
	old := question("expired", user)
	old.TS -= 299999
	q.Accept(old, true)
	q.Accept(question("revoked", lin), true)
	q.Accept(question("next", user), true)
	revoked.Store(true)
	offset.Store(10)
	close(release)
	finish(t, q)
	if !slices.Equal(ids, []string{"1", "expired", "next"}) {
		t.Fatal(ids)
	}
}

func TestConcurrentDeduplication(t *testing.T) {
	cfg := testConfig(t)
	var runs atomic.Int32
	cfg.Run = func(context.Context, []Message, *Invite) error { runs.Add(1); return nil }
	q := New(t.Context(), cfg)
	defer q.Cancel()
	var group sync.WaitGroup
	for range 50 {
		group.Add(1)
		go func() { defer group.Done(); q.Accept(question("one", user), true) }()
	}
	group.Wait()
	finish(t, q)
	if runs.Load() != 1 {
		t.Fatal(runs.Load())
	}
}

func TestCancelFromReport(t *testing.T) {
	cfg := testConfig(t)
	var q *Queue
	cfg.Report = func(state, detail string) {
		if state != "busy" || !q.Busy() {
			t.Error(state, detail)
		}
		q.Cancel()
	}
	cfg.Run = func(context.Context, []Message, *Invite) error { t.Error("started after cancellation"); return nil }
	q = New(t.Context(), cfg)
	q.Accept(question("1", user), true)
	finish(t, q)
}

func TestRevokedWhileClassifying(t *testing.T) {
	cfg := testConfig(t)
	started, release := make(chan struct{}), make(chan struct{})
	var revoked atomic.Bool
	cfg.Authorized = func(m Message) bool { return m.UID != lin.UID || !revoked.Load() }
	var ran []string
	cfg.Group = func(context.Context, []Message) ([][]string, error) {
		revoked.Store(true)
		return [][]string{{"2", "3"}}, nil
	}
	cfg.Run = func(ctx context.Context, batch []Message, _ *Invite) error {
		if batch[0].ID == "1" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		for _, m := range batch {
			ran = append(ran, m.ID)
		}
		return nil
	}
	q := New(t.Context(), cfg)
	defer q.Cancel()
	q.Accept(question("1", user), true)
	waitFor(t, started)
	q.Accept(question("2", lin), true)
	q.Accept(question("3", user), true)
	close(release)
	finish(t, q)
	if !slices.Equal(ran, []string{"1", "3"}) {
		t.Fatal(ran)
	}
}

func TestQueueControlsAndDiscussion(t *testing.T) {
	cfg := testConfig(t)
	var ran []string
	cfg.Run = func(ctx context.Context, ms []Message, _ *Invite) error {
		for _, m := range ms {
			ran = append(ran, m.Text)
		}
		return nil
	}
	q := New(t.Context(), cfg)
	defer q.Cancel()
	if err := q.Pause(true); err != nil {
		t.Fatal(err)
	}
	a, b := question("a", user), question("b", peer)
	a.Text += " a"
	b.Text += " b"
	b.DiscussionID = "root"
	if !q.Accept(a, true) || !q.Accept(b, true) {
		t.Fatal("refused paused")
	}
	if err := q.Move("b", 0); err != nil {
		t.Fatal(err)
	}
	if err := q.Edit("b", "伪造"); err == nil {
		t.Fatal("edited a remote message")
	}
	if err := q.Local(Message{ID: "mine", Role: "local", Text: "本机"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := q.Edit("mine", "改后"); err != nil {
		t.Fatal(err)
	}
	if err := q.Discussion("root", "paused"); err != nil {
		t.Fatal(err)
	}
	ms, paused := q.Snapshot()
	if !paused || len(ms) != 3 || ms[0].ID != "b" {
		t.Fatal(ms, paused)
	}
	q.Connected(false)
	if err := q.Pause(false); err != nil {
		t.Fatal(err)
	}
	finish(t, q)
	if !slices.Equal(ran, []string{"改后"}) {
		t.Fatal(ran)
	}
	q.Connected(true)
	finish(t, q)
	if !slices.Equal(ran, []string{"改后", a.Text}) {
		t.Fatal(ran)
	}
	if err := q.Discussion("root", "active"); err != nil {
		t.Fatal(err)
	}
	finish(t, q)
	if !slices.Equal(ran, []string{"改后", a.Text, b.Text}) {
		t.Fatal(ran)
	}
	q.Pause(true)
	b.ID = "other"
	q.Accept(b, true)
	if err := q.Discussion("root", "ended"); err != nil {
		t.Fatal(err)
	}
	if ms, _ = q.Snapshot(); len(ms) != 0 {
		t.Fatal(ms)
	}
}

func TestReleaseReservedQuestionAfterControlChange(t *testing.T) {
	for _, change := range []string{"paused", "ended", "revoked"} {
		t.Run(change, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.Policy = func() Config { return cfg }
			q := New(t.Context(), cfg)
			defer q.Cancel()
			if err := q.Pause(true); err != nil {
				t.Fatal(err)
			}
			m := question("pending", user)
			m.DiscussionID = "primary"
			if !q.Accept(m, true) {
				t.Fatal("not queued")
			}
			_, release, err := q.Claim(m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if change == "revoked" {
				cfg.Allow = nil
				err = q.Recheck()
			} else {
				err = q.Discussion(m.DiscussionID, change)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = release(false); err != nil {
				t.Fatal(err)
			}
			items, _ := q.Snapshot()
			if change == "paused" {
				if len(items) != 1 || items[0].DiscussionState != "paused" {
					t.Fatal("pause must keep the input")
				}
				if _, _, err = q.Claim(m.ID); err == nil {
					t.Fatal("reserved a paused discussion")
				}
			} else if len(items) != 0 {
				t.Fatal("cancelled input left behind after releasing the insertion")
			}
		})
	}
}
