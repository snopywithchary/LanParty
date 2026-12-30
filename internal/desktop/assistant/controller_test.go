package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/wake"
)

const (
	thread   = "01920000-0000-7000-8000-000000000001"
	original = "01920000-0000-7000-8000-000000000002"
	owner    = "1234567890123456789012"
	sender   = "1234567890123456789013"
)

type storeStub struct {
	state                 binding.State
	legacy                *binding.Config
	saves, clears, aborts int
	failIntent            bool
}

func (s *storeStub) Load(profile.Account) (binding.State, error)     { return s.state, nil }
func (s *storeStub) Legacy(profile.Account) (*binding.Config, error) { return s.legacy, nil }
func (s *storeStub) Clear(profile.Account) error {
	s.clears++
	s.state = binding.State{}
	s.legacy = nil
	return nil
}
func (s *storeStub) Abort(_ profile.Account, id string) error {
	if s.state.Fork == nil || s.state.Fork.RequestID != id {
		return invalid
	}
	s.aborts++
	s.state.Fork = nil
	return nil
}
func (s *storeStub) Save(_ profile.Account, state binding.State) error {
	if s.failIntent && len(state.Pending) > 0 && state.Pending[0].Attempted {
		return errors.New("simulated disk full")
	}
	s.saves++
	// Avoid sharing pointers with the process that wrote the checkpoint.
	s.state = binding.State{}
	return json.Unmarshal(encode(state), &s.state)
}

type prepared func(context.Context, string, string, string) (string, error)

func (f prepared) Prepare(ctx context.Context, mode, id, name string) (string, error) {
	return f(ctx, mode, id, name)
}

type modelFunc func(context.Context, string, string, codex.Options) (codex.Answer, error)

func (f modelFunc) Ask(ctx context.Context, id, text string, o codex.Options) (codex.Answer, error) {
	return f(ctx, id, text, o)
}

type service struct {
	t                 *testing.T
	store             *storeStub
	receipt           json.RawMessage
	unknown, volatile bool
	actions           []string
	sends             int
	onReceipt         func()
}

func (p *service) Call(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, invalid
}
func (p *service) Assistant(ctx context.Context, version, action string, data json.RawMessage) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if version != "version-of-this-bot" {
		p.t.Error("stale version")
	}
	p.actions = append(p.actions, action)
	switch action {
	case "bot":
		return encode(map[string]string{"cursor": "4"}), nil
	case "bot.busy":
		return encode(true), nil
	case "context.get":
		return json.RawMessage(`{"messages":[],"assistants":[]}`), nil
	case "receipt":
		if p.onReceipt != nil {
			p.onReceipt()
		}
		if p.receipt != nil {
			return p.receipt, nil
		}
		return encode(nil), nil
	case "send":
		if !p.volatile && (len(p.store.state.Pending) != 1 || !p.store.state.Pending[0].Attempted) {
			p.t.Error("sent before durable intent")
		}
		p.sends++
		var msg struct {
			RequestID, Text, ReplyTo string
			QuestionIDs              []string
		}
		if json.Unmarshal(data, &msg) != nil || msg.RequestID != "wake-"+msg.ReplyTo || msg.Text != "SAFE" || !slices.Equal(msg.QuestionIDs, []string{msg.ReplyTo}) {
			p.t.Error("bad post")
		}
		if p.unknown {
			return nil, &client.Error{Code: "unknown", Message: "检查回执"}
		}
		p.receipt = post(msg.ReplyTo)
		return p.receipt, nil
	}
	return nil, invalid
}

func post(id string) json.RawMessage {
	return encode(wake.Message{ID: "sent", Role: "bot", UID: owner + "-bot", ReplyTo: id, RequestID: "wake-" + id, Text: "SAFE"})
}

func question(n int) wake.Message {
	return wake.Message{ID: fmt.Sprintf("q%d", n), Kind: "message", UID: sender, Role: "human", From: "小林", TS: time.Now().UnixMilli(), Cursor: strconv.Itoa(n), Text: "@小助 进度",
		Assistants: []wake.Member{{Role: "bot", UID: owner + "-bot", Name: "小助", By: "组长"}}}
}

func setup(t *testing.T) (*Controller, *service, binding.Config) {
	t.Helper()
	cfg := binding.Config{Version: "version-of-this-bot", Name: "小助", Root: t.TempDir(), Managed: true, Mode: "managed", Thread: thread, GroupTools: true, People: []binding.Person{{UID: sender, Name: "小林"}}}
	s := &storeStub{state: binding.State{Config: &cfg}}
	p := &service{t: t, store: s}
	c := New(t.Context(), s, profile.Account{Name: "组长", MemberID: owner}, Hooks{Members: func() []wake.Member {
		return []wake.Member{
			{Name: "小林", UID: sender, Role: "human"}, {Name: "小助", UID: owner + "-bot", Role: "bot", By: "组长"}}
	}, Changed: func(Status, bool) {}})
	if err := c.load(); err != nil {
		t.Fatal(err)
	}
	c.Online(p)
	t.Cleanup(func() { c.stop(false); c.Offline() })
	return c, p, cfg
}

func runModel(t *testing.T, c *Controller, cfg binding.Config, model modelFunc) *run {
	t.Helper()
	if err := c.register(c.ctx, c.connection(), cfg, model); err != nil {
		t.Fatal(err)
	}
	return c.current
}

func checkpoint(cfg binding.Config) binding.Pending {
	return binding.Pending{Version: cfg.Version, Kind: "reply", ThreadID: thread, ClientID: "client1", TurnID: "turn1", RequestID: "wake-q5", StartedAt: time.Now().Add(-time.Minute), Deadline: time.Now().Add(time.Minute), Messages: encode([]wake.Message{question(5)})}
}

func TestImportOnlyFirstSuccessfulLocalPrompt(t *testing.T) {
	c, _, cfg := setup(t)
	cfg.Import = "sample history"
	var prompts []string
	r := &run{c: c, ctx: t.Context(), cfg: cfg, model: modelFunc(func(_ context.Context, _, text string, o codex.Options) (codex.Answer, error) {
		prompts = append(prompts, text)
		if len(prompts) == 2 {
			return codex.Answer{}, codex.ErrDisconnected
		}
		return codex.Answer{Text: "answer"}, nil
	})}
	job := checkpoint(cfg)
	for i, kind := range []string{"reply", "local", "local", "local"} {
		job.Kind = kind
		_, err := r.ask(t.Context(), &job, "sample", nil, false)
		if (i == 1) != (err != nil) {
			t.Fatal(i, err)
		}
	}
	expected := "sample" + codex.ImportHeader + cfg.Import
	if prompts[0] != "sample" || prompts[1] != expected || prompts[2] != expected || prompts[3] != "sample" || r.config().Import != "" {
		t.Fatal("import scope or retry")
	}
}

func TestFailedSteerDoesNotLeakIntoLaterCheckpoint(t *testing.T) {
	c, _, cfg := setup(t)
	job := checkpoint(cfg)
	var r *run
	r = &run{c: c, ctx: t.Context(), cfg: cfg, model: modelFunc(func(_ context.Context, _, _ string, o codex.Options) (codex.Answer, error) {
		add := &insertion{msg: question(6)}
		r.addition = add
		bad := codex.TurnRef{ThreadID: job.ThreadID, ClientID: job.ClientID, TurnID: "other-turn", InputIDs: []string{"extra"}}
		if err := o.Save(bad); err == nil {
			t.Fatal("accepted unexpected turn")
		}
		if add.sent || r.addition != nil {
			t.Fatal("failed addition survived checkpoint rejection")
		}
		return codex.Answer{}, o.Save(codex.TurnRef{ThreadID: job.ThreadID, ClientID: job.ClientID, TurnID: job.TurnID})
	})}
	r.pending = []binding.Pending{job}
	if _, err := r.ask(t.Context(), &job, "", nil, true); err != nil {
		t.Fatal(err)
	}
	var msgs []wake.Message
	if json.Unmarshal(job.Messages, &msgs) != nil || len(msgs) != 1 || msgs[0].ID != question(5).ID {
		t.Fatal("unconfirmed steer was persisted")
	}
}

func TestDisableInterruptsActivation(t *testing.T) {
	c, p, _ := setup(t)
	c.op.Lock()
	ctx, finish := c.activation(c.connection())
	done := make(chan error, 1)
	go func() { _, err := c.Execute("disable", encode(map[string]any{})); done <- err }()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		finish()
		c.op.Unlock()
		<-done
		t.Fatal("disable waited for the CLI deadline")
	}
	finish()
	c.op.Unlock()
	if err := <-done; err != nil || p.store.state.Config == nil || !p.store.state.Config.Disabled || len(p.actions) != 0 {
		t.Fatal("activation survived disable", err)
	}
}

func TestDisconnectDuringReceiptLookupPreservesCheckpoint(t *testing.T) {
	c, p, cfg := setup(t)
	c.saved.Pending = []binding.Pending{checkpoint(cfg)}
	p.onReceipt = c.Offline
	r := runModel(t, c, cfg, func(context.Context, string, string, codex.Options) (codex.Answer, error) {
		t.Error("disconnected lookup must not start a model")
		return codex.Answer{}, offline
	})
	r.recovering.Wait()
	if p.sends != 0 || p.store.saves != 0 || len(r.pending) != 1 {
		t.Fatal("lost original checkpoint on disconnect")
	}
}

func TestRecoveryNeverResubmits(t *testing.T) {
	for _, tc := range []struct {
		name               string
		reads, posts, left int
	}{
		{"sent", 0, 0, 0}, {"unknown", 0, 0, 1}, {"valid", 1, 1, 0}, {"steered", 1, 0, 0}, {"attachments", 1, 0, 1},
		{"expired", 1, 1, 0}, {"revoked", 0, 0, 0}, {"group", 0, 0, 0}, {"mismatchedReceipt", 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p, cfg := setup(t)
			j := checkpoint(cfg)
			switch tc.name {
			case "sent":
				p.receipt = post("q5")
				j.Attempted = true
			case "unknown":
				j.Attempted = true
			case "mismatchedReceipt":
				p.receipt = post("unrelated")
			case "attachments":
				j.Outputs = []binding.Output{{Name: "unverifiable.pdf", Size: 1}}
			case "expired":
				j.Deadline = time.Now().Add(-time.Second)
			case "group":
				j.Kind = "group"
			case "revoked":
				cfg.People = []binding.Person{{Name: "另一人", UID: owner}}
			}
			c.saved.Pending = []binding.Pending{j}
			reads := 0
			r := runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
				reads++
				if !slices.Contains(p.actions, "receipt") || prompt != "" || id != thread || o.Previous == nil || o.Previous.ClientID != j.ClientID || o.Previous.TurnID != j.TurnID {
					t.Error("recovery must query the receipt before a read-only lookup")
				}
				if tc.name == "steered" {
					return codex.Answer{}, codex.ErrMismatch
				}
				text := "SAFE"
				return codex.Answer{TurnID: j.TurnID, Text: text}, nil
			})
			r.recovering.Wait()
			if reads != tc.reads || p.sends != tc.posts || len(r.pending) != tc.left {
				t.Fatalf("reads %d, sends %d, pending %d, actions %v", reads, p.sends, len(r.pending), p.actions)
			}
			if tc.left == 1 {
				p.receipt = post("q5")
				err := r.review()
				r.recovering.Wait()
				if err != nil || r.lastErr != nil || p.sends != 0 || reads != tc.reads || len(r.pending) != 0 {
					t.Fatal("review must only check receipt", err)
				}
			}
		})
	}
}

func TestPostIntentAndRegistrationFence(t *testing.T) {
	for _, kind := range []string{"success", "temporary", "disk", "unknown", "wrongTurn"} {
		t.Run(kind, func(t *testing.T) {
			c, p, cfg := setup(t)
			p.volatile = kind == "temporary"
			c.remember = !p.volatile
			p.unknown = kind == "unknown"
			p.store.failIntent = kind == "disk"
			calls := 0
			r := runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
				calls++
				if id != thread || prompt == "" || o.Previous != nil {
					t.Error("unexpected model call")
				}
				ref := codex.TurnRef{ThreadID: id, ClientID: "unique1", StartedAt: time.Now()}
				if err := o.Save(ref); err != nil {
					return codex.Answer{}, err
				}
				if !p.volatile && len(p.store.state.Pending) != 1 {
					t.Error("missing input checkpoint")
				}
				ref.TurnID = "turn"
				if err := o.Save(ref); err != nil {
					return codex.Answer{}, err
				}
				if kind == "wrongTurn" {
					ref.TurnID = "other"
				}
				return codex.Answer{TurnID: ref.TurnID, Text: "SAFE"}, nil
			})
			c.Accept(question(4))
			c.Accept(question(5))
			c.Accept(question(5))
			r.queue.Wait()
			expected := 1
			if kind == "disk" || kind == "wrongTurn" {
				expected = 0
			}
			if calls != 1 || p.sends != expected {
				t.Fatalf("model=%d sent=%d error=%v actions=%v", calls, p.sends, r.lastErr, p.actions)
			}
			if p.volatile && p.store.saves > 0 {
				t.Fatal("temporary binding written to disk")
			}
			if p.unknown {
				if r.review() == nil || p.sends != 1 || len(r.pending) != 1 || !r.pending[0].Attempted {
					t.Fatal("ambiguous send was forgotten or retried")
				}
				p.receipt = post("q5")
				if err := r.review(); err != nil || p.sends != 1 || len(r.pending) != 0 {
					t.Fatal("unable to confirm original post")
				}
			}
		})
	}
}

func TestDisableCancelsLateResultAndQueuedQuestions(t *testing.T) {
	c, p, cfg := setup(t)
	started := make(chan struct{})
	r := runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
		ref := codex.TurnRef{ThreadID: id, ClientID: "unique1", TurnID: "turn", StartedAt: time.Now()}
		if err := o.Save(ref); err != nil {
			return codex.Answer{}, err
		}
		close(started)
		<-ctx.Done()
		return codex.Answer{TurnID: ref.TurnID, Text: "SAFE"}, nil
	})
	c.Accept(question(5))
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("model not called")
	}
	c.Accept(question(6))
	if err := c.disable(); err != nil {
		t.Fatal(err)
	}
	if p.sends != 0 || p.store.state.Config == nil || !p.store.state.Config.Disabled || r.ctx.Err() == nil || c.snapshot().Enabled {
		t.Fatal("late reply after disable")
	}
}

func TestCreateIntentAndManagedGuard(t *testing.T) {
	for _, kind := range []string{"unknown", "rejected", "created"} {
		t.Run(kind, func(t *testing.T) {
			c, p, cfg := setup(t)
			cfg.Managed, cfg.GroupTools, cfg.Mode, cfg.Thread = false, false, "new", ""
			model := prepared(func(ctx context.Context, mode, id, name string) (string, error) {
				if f := p.store.state.Fork; f == nil || f.Source != "" || id != "" || mode != "new" || !f.Config.GroupTools {
					t.Fatal("creation without durable intent")
				}
				switch kind {
				case "unknown":
					return "", codex.ErrPrepareUnknown
				case "rejected":
					return "", codex.ErrProject
				}
				return original, nil
			})
			err := c.create(c.ctx, model, &cfg, true)
			switch kind {
			case "rejected":
				if !errors.Is(err, codex.ErrProject) || p.store.aborts != 1 || c.saved.Fork != nil {
					t.Fatal("preflight failed to roll back")
				}
			case "unknown":
				if !errors.Is(err, blocked) || c.load() != blocked || p.store.aborts != 0 {
					t.Fatal("lost creation replayed")
				}
			case "created":
				if err != nil || !cfg.Managed || !cfg.GroupTools || cfg.Thread != original || c.load() != blocked {
					t.Fatal("must not register before commit")
				}
			}
		})
	}
	c, _, cfg := setup(t)
	in := request{Name: "新助手", Root: cfg.Root, Allowed: []string{sender}}
	got, err := c.selection(in)
	if err != nil || got.Thread != thread || !got.GroupTools || got.Source != "" {
		t.Fatal("rename lost binding", err)
	}
	for _, mode := range []string{"managed", "fork", "new", ""} {
		in.SessionMode, in.Thread = mode, original
		if _, err := c.selection(in); err == nil {
			t.Fatal("accepted a supplied source thread", mode)
		}
	}
	in.SessionMode = "copy"

	got, err = c.selection(in)
	if err != nil || got.Managed || got.Thread != "" || got.Source != "" || got.Mode != "new" {
		t.Fatal("copy must only create a new binding", err)
	}

	in.Thread, in.SessionMode = "", "fork"
	if _, err := c.selection(in); err == nil {
		t.Fatal("accepted fork")
	}
	in.SessionMode, in.Root = "", t.TempDir()
	got, err = c.selection(in)
	if err != nil || got.Managed || got.Thread != "" || got.Mode != "new" {
		t.Fatal("changing projects must start a fresh session", err)
	}
}

func TestReplaceUnpreparedSessionOnce(t *testing.T) {
	c, p, old := setup(t)
	old.GroupTools, old.Source = false, original
	c.saved.Config = &old
	in := request{Name: old.Name, Root: old.Root, Allowed: []string{sender}}
	cfg, err := c.selection(in)
	if err != nil || cfg.Managed || cfg.Mode != "new" || cfg.Thread != "" || cfg.Source != "" {
		t.Fatal("would reuse previous session", err)
	}
	const fresh = "01920000-0000-7000-8000-000000000003"
	calls := 0
	create := prepared(func(_ context.Context, mode, id, name string) (string, error) {
		calls++
		if mode != "new" || id != "" || name != old.Name || p.store.state.Config.Thread != old.Thread {
			t.Fatal("old session not preserved through creation")
		}
		return fresh, nil
	})
	c.saved.Pending = []binding.Pending{checkpoint(old)}
	cfg = old
	if err := c.restoreSession(c.ctx, create, &cfg); err != nil || calls != 0 || cfg.Thread != old.Thread || cfg.GroupTools {
		t.Fatal("switched during pending task", err)
	}
	c.saved.Pending = nil
	if err := c.restoreSession(c.ctx, create, &cfg); err != nil || cfg.Version != old.Version {
		t.Fatal("changed assistant identity while upgrading", err)
	}
	next := New(c.ctx, p.store, c.account, c.hooks)
	if err = next.load(); err != nil {
		t.Fatal(err)
	}
	got, err := next.selection(in)
	if err != nil || !got.GroupTools || !got.Managed || got.Thread != fresh || calls != 1 {
		t.Fatal("lost tool binding after restart", err)
	}
}

func TestOldSessionOnlyChecksPendingTasks(t *testing.T) {
	c, p, old := setup(t)
	old.GroupTools = false
	j := checkpoint(old)
	j.Attempted = true
	c.saved.Pending = []binding.Pending{j}
	r := runModel(t, c, old, func(context.Context, string, string, codex.Options) (codex.Answer, error) {
		t.Error("submitted to an old session")
		return codex.Answer{}, invalid
	})
	r.recovering.Wait()
	if len(r.pending) != 1 {
		t.Fatal("dropped pending receipt")
	}
	if _, err := r.ask(c.ctx, &j, "new task", nil, false); !errors.Is(err, invalid) {
		t.Fatal("old session accepted a turn", err)
	}
	select {
	case <-c.change:
	default:
	}
	p.receipt = post("q5")
	if err := r.review(); err != nil {
		t.Fatal(err)
	}
	if c.snapshot().Pending != 0 || p.sends != 0 {
		t.Fatal("incorrect reconciliation")
	}
	select {
	case <-c.change:
	default:
		t.Fatal("controller not notified to create a new thread")
	}
}

func TestLocalWhileDisconnectedAndResumeReply(t *testing.T) {
	c, p, cfg := setup(t)
	started, done := make(chan struct{}), make(chan struct{})
	var order []string
	r := runModel(t, c, cfg, func(ctx context.Context, id, text string, o codex.Options) (codex.Answer, error) {
		if _, limited := ctx.Deadline(); limited {
			t.Error("execution deadline")
		}
		ref := codex.TurnRef{ThreadID: id, ClientID: fmt.Sprint(len(order)), TurnID: fmt.Sprint("turn", len(order)), StartedAt: time.Now()}
		if err := o.Save(ref); err != nil {
			return codex.Answer{}, err
		}
		order = append(order, text)
		if len(order) == 1 {
			close(started)
			select {
			case <-ctx.Done():
				return codex.Answer{}, ctx.Err()
			case <-done:
			}
		}
		return codex.Answer{TurnID: ref.TurnID, Text: "SAFE"}, nil
	})
	c.Accept(question(5))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("not started")
	}
	c.Accept(question(6))
	c.Offline()
	c.refresh()
	close(done)
	r.queue.Wait()
	if r.ctx.Err() != nil || len(r.pending) != 1 || r.pending[0].Answer != "SAFE" || p.sends != 0 {
		t.Fatal("offline completion", r.pending, p.sends)
	}
	if _, err := c.Execute("local", encode(map[string]string{"text": "仅在本机"})); err != nil {
		t.Fatal(err)
	}
	r.queue.Wait()
	if len(order) != 2 || order[1] != "[本机]\n仅在本机" || p.sends != 0 {
		t.Fatal(order, p.sends)
	}
	if err := r.queue.Remove("q6"); err != nil {
		t.Fatal(err)
	}
	c.Online(p)
	c.refresh()
	r.recovering.Wait()
	r.queue.Wait()
	if len(order) != 2 || p.sends != 1 || len(r.pending) != 0 {
		t.Fatal("published twice or reran", len(order), p.sends, r.pending)
	}
}

func TestPausedEditsAndDisabledRestart(t *testing.T) {
	c, p, cfg := setup(t)
	r := runModel(t, c, cfg, func(context.Context, string, string, codex.Options) (codex.Answer, error) {
		t.Error("paused queue ran")
		return codex.Answer{}, invalid
	})
	if _, err := c.Execute("pause", encode(map[string]bool{"paused": true})); err != nil {
		t.Fatal(err)
	}
	c.Accept(question(5))
	if _, err := c.Execute("local", encode(map[string]string{"text": "本机"})); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Execute("edit", encode(map[string]string{"id": "q5", "text": "伪造"})); err == nil {
		t.Fatal("edited member input")
	}
	next, paused := r.queue.Snapshot()
	if !paused || len(next) != 2 {
		t.Fatal(next, paused)
	}
	if _, err := c.Execute("disable", encode(map[string]any{})); err != nil {
		t.Fatal(err)
	}
	if p.store.state.Config == nil || !p.store.state.Config.Disabled || p.store.state.Config.Thread != thread {
		t.Fatal("discarded binding")
	}
	c.refresh()
	if c.current != nil {
		t.Fatal("reactivated disabled binding")
	}
	if _, err := c.Execute("delete", encode(map[string]any{})); err != nil || p.store.state.Config != nil {
		t.Fatal("could not delete", err)
	}
}

func TestGroupViewExcludesPrivateState(t *testing.T) {
	ctx := t.Context()
	c := New(ctx, nil, profile.Account{}, Hooks{Changed: func(Status, bool) {}})
	q := wake.New(ctx, wake.Config{})
	defer q.Cancel()
	if err := q.Pause(true); err != nil {
		t.Fatal(err)
	}
	if err := q.Local(wake.Message{ID: "local", Role: "local", Text: "PRIVATE_TEXT", Files: []wake.File{{Name: "PRIVATE_FILE"}}}, nil); err != nil {
		t.Fatal(err)
	}
	c.current = &run{ctx: ctx, queue: q, model: codex.NewRuntime(codex.Config{}, nil)}
	c.studio.append(codex.Event{Kind: "output", Text: "PRIVATE_LOG"})
	c.studio.append(codex.Event{Kind: "approval", ID: "PRIVATE_PROMPT", Text: "PRIVATE_COMMAND"})
	c.update(func(s *Status) {
		s.Target = "local"
		s.TaskToken = "PRIVATE_TOKEN"
		s.Detail = "PRIVATE_DETAIL"
		s.Waiting = "approval"
		s.Mode = "direct"
	})
	view := string(encode(c.groupView()))
	if strings.Contains(view, "PRIVATE") || strings.Contains(view, "approval") || !strings.Contains(view, `"queued":0`) {
		t.Fatal(view)
	}
	for _, op := range []string{"groupRespond", "groupStop", "groupSteer"} {
		if _, err := c.control(op, request{GroupTurn: "PRIVATE_TOKEN", ID: "PRIVATE_PROMPT"}); err == nil {
			t.Fatal(op)
		}
	}
}

func TestGroupApprovalPolicy(t *testing.T) {
	for _, op := range []string{"", "owner", "approved"} {
		cfg := binding.Config{GroupTools: true, Reviewer: "auto_review", Sandbox: "workspaceWrite"}
		c := New(t.Context(), nil, profile.Account{}, Hooks{Changed: func(Status, bool) {}})
		r := &run{ctx: t.Context(), cfg: cfg, c: c}
		r.model = modelFunc(func(_ context.Context, _, _ string, o codex.Options) (codex.Answer, error) {
			s := o.Settings
			if op == "" && (s.Reviewer != "user" || s.Sandbox != "readOnly") {
				t.Fatal("unapproved write policy", s)
			}
			if op != "" && (s.Reviewer != cfg.Reviewer || s.Sandbox != cfg.Sandbox) {
				t.Fatal("overrode native approval policy", s)
			}
			return codex.Answer{}, nil
		})
		job := newJob(t.Context(), "reply", cfg, []wake.Message{{ID: "q", Operation: op}}, nil)
		if _, err := r.ask(t.Context(), &job, "question", nil, false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeferredThreadKeepsOriginalUntilResume(t *testing.T) {
	for _, cause := range []error{codex.ErrArchived, codex.ErrWriterBusy} {
		t.Run(cause.Error(), func(t *testing.T) { checkDeferred(t, cause) })
	}
}

func checkDeferred(t *testing.T, cause error) {
	c, p, cfg := setup(t)
	var attempts []string
	r := runModel(t, c, cfg, func(_ context.Context, id, text string, o codex.Options) (codex.Answer, error) {
		if id != thread || o.Previous != nil {
			t.Error("unexpected target or duplicate submission")
		}
		attempts = append(attempts, text)
		if len(attempts) == 1 {
			return codex.Answer{}, cause
		}
		ref := codex.TurnRef{ThreadID: id, ClientID: "client1", TurnID: "turn1", StartedAt: time.Now()}
		if err := o.Save(ref); err != nil {
			return codex.Answer{}, err
		}
		return codex.Answer{TurnID: ref.TurnID, Text: "SAFE"}, nil
	})
	c.Accept(question(5))
	r.queue.Wait()
	next, paused := r.queue.Snapshot()
	if !paused || len(next) != 1 || next[0].ID != "q5" || p.sends != 0 || len(r.pending) != 0 || c.snapshot().Detail != cause.Error() || c.snapshot().WriterBusy != (cause == codex.ErrWriterBusy) {
		t.Fatalf("unexpected queue state: paused=%v queued=%d sends=%d status=%q", paused, len(next), p.sends, c.snapshot().Detail)
	}
	if _, err := c.Execute("resume", encode(map[string]bool{})); err != nil {
		t.Fatal(err)
	}
	r.queue.Wait()
	next, paused = r.queue.Snapshot()
	if paused || len(next) != 0 || p.sends != 1 || len(r.pending) != 0 || len(attempts) != 2 || attempts[0] != attempts[1] || c.snapshot().WriterBusy {
		t.Fatal("original input was lost or repeated", paused, len(next), p.sends, len(attempts))
	}
}
