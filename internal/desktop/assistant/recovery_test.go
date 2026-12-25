package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/wake"
)

type recoveryStore struct {
	*storeStub
	rejected int
}

func (s *recoveryStore) Rejected(a profile.Account, p binding.Pending) error {
	if len(s.state.Pending) != 1 || s.state.Pending[0].ClientID != p.ClientID {
		return invalid
	}
	s.rejected++
	s.state.Pending = nil
	return nil
}

func TestAccountRefusalRetainsInputAndPauses(t *testing.T) {
	for _, when := range []string{"preflight", "explicit", "timeout", "turn-failed"} {
		t.Run(when, func(t *testing.T) {
			c, p, cfg := setup(t)
			s := &recoveryStore{storeStub: p.store}
			c.store = s
			var calls int
			r := runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
				calls++
				if when == "preflight" {
					return codex.Answer{}, codex.ErrAccount
				}
				ref := codex.TurnRef{ThreadID: id, ClientID: "input", StartedAt: time.Now()}
				if when == "turn-failed" {
					ref.TurnID = "failed"
				}
				if err := o.Save(ref); err != nil {
					return codex.Answer{}, err
				}
				if when == "explicit" {
					return codex.Answer{}, codex.ErrAccountRejected
				}
				if when == "turn-failed" {
					return codex.Answer{}, errors.Join(codex.ErrAccount, codex.ErrInterrupted)
				}
				return codex.Answer{}, codex.ErrTimeout
			})
			if err := r.queue.Local(wake.Message{ID: "local", Role: "local", Text: "task"}, nil); err != nil {
				t.Fatal(err)
			}
			r.queue.Wait()
			queued, paused := r.queue.Snapshot()
			if calls != 1 || c.snapshot().State != "error" {
				t.Fatal(calls, c.snapshot())
			}
			switch when {
			case "timeout":
				if len(queued) != 0 || len(s.state.Pending) != 1 || s.rejected != 0 {
					t.Fatal("ambiguous input returned to queue")
				}
			case "turn-failed":
				if !paused || len(queued) != 0 || len(s.state.Pending) != 0 || s.rejected != 0 {
					t.Fatal("completed failed turn must not run again")
				}
			default:
				if !paused || len(queued) != 1 || queued[0].Text != "task" || len(s.state.Pending) != 0 || len(r.pending) != 0 || (s.rejected == 1) != (when == "explicit") {
					t.Fatal(paused, len(queued), s.rejected, len(r.pending))
				}
			}
		})
	}
}

func TestRecoverAcknowledgedStartWithoutCreatingAgain(t *testing.T) {
	c, p, cfg := setup(t)
	cfg.Managed, cfg.GroupTools, cfg.Mode, cfg.Thread = false, false, "new", ""
	if err := c.create(c.ctx, prepared(func(context.Context, string, string, string) (string, error) { return original, nil }), &cfg, true); err != nil {
		t.Fatal(err)
	}
	if f := p.store.state.Fork; f == nil || f.Thread != original {
		t.Fatal("acknowledgement missing")
	}
	next := New(c.ctx, p.store, c.account, c.hooks)
	if err := next.load(); err != nil {
		t.Fatal(err)
	}
	v := p.store.state
	if v.Fork != nil || v.Config == nil || !v.Config.Managed || v.Config.Thread != original || !v.Config.GroupTools || v.Config.Source != "" {
		t.Fatal("did not finalize acknowledged thread")
	}
}

func TestOfflineBootstrapAndPendingControls(t *testing.T) {
	c, p, cfg := setup(t)
	c.Offline()
	calls := 0
	r := runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
		calls++
		if err := o.Save(codex.TurnRef{ThreadID: id, ClientID: "one", TurnID: "t", StartedAt: time.Now()}); err != nil {
			return codex.Answer{}, err
		}
		return codex.Answer{TurnID: "t", Text: "LOCAL"}, nil
	})
	if !c.snapshot().Enabled || c.snapshot().Registered {
		t.Fatal(c.snapshot())
	}
	if _, err := c.Execute("local", encode(map[string]string{"text": "offline"})); err != nil {
		t.Fatal(err)
	}
	r.queue.Wait()
	if calls != 1 || len(p.actions) != 0 {
		t.Fatal(calls, p.actions)
	}
}

type discussionService struct {
	*service
	state string
}

func (p discussionService) Call(ctx context.Context, action string, data json.RawMessage) (json.RawMessage, error) {
	if action != "discussion.state" {
		return nil, invalid
	}
	return encode(map[string]string{"id": "root", "state": p.state}), nil
}
func TestReconnectRestoresDiscussionState(t *testing.T) {
	for _, state := range []string{"paused", "active", "ended"} {
		t.Run(state, func(t *testing.T) {
			c, p, cfg := setup(t)
			r := runModel(t, c, cfg, func(context.Context, string, string, codex.Options) (codex.Answer, error) {
				t.Error("unexpected execution")
				return codex.Answer{}, invalid
			})
			if err := r.queue.Pause(true); err != nil {
				t.Fatal(err)
			}
			m := question(6)
			m.DiscussionID = "root"
			m.DiscussionState = "paused"
			if !r.queue.Accept(m, true) {
				t.Fatal("paused question rejected")
			}
			c.Offline()
			c.refresh()
			c.Online(discussionService{p, state})
			c.refresh()
			r.recovering.Wait()
			ms, paused := r.queue.Snapshot()
			if !paused || state == "ended" && len(ms) > 0 || state != "ended" && (len(ms) != 1 || ms[0].DiscussionState != state) {
				t.Fatal(state, ms)
			}
		})
	}
}
func TestManualReviewMatchesOriginalInputWithoutRestart(t *testing.T) {
	c, p, cfg := setup(t)
	j := checkpoint(cfg)
	c.saved.Pending = []binding.Pending{j}
	reads := 0
	r := runModel(t, c, cfg, func(ctx context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
		if prompt != "" || o.Previous == nil || o.Previous.ClientID != j.ClientID {
			t.Error("resubmitted input")
		}
		reads++
		if reads == 1 {
			return codex.Answer{}, codex.ErrUnconfirmed
		}
		return codex.Answer{TurnID: j.TurnID, Text: "SAFE"}, nil
	})
	r.recovering.Wait()
	if p.sends != 0 || len(r.pending) != 1 {
		t.Fatal("unconfirmed recovery changed state")
	}
	if _, e := c.Execute("review", encode(map[string]string{})); e != nil {
		t.Fatal(e)
	}
	r.recovering.Wait()
	if reads != 2 || p.sends != 1 || len(r.pending) != 0 {
		t.Fatal(reads, p.sends, len(r.pending))
	}
}

type classifierStore struct {
	*storeStub
	items []wake.Message
}

func (s *classifierStore) LoadQueue() ([]wake.Message, bool, error) { return s.items, true, nil }
func (s *classifierStore) SaveQueue(ms []wake.Message, _ bool, _ []wake.Blob) error {
	s.items = ms
	return nil
}
func (s *classifierStore) Handled(id string) (bool, error) { return false, nil }

func TestRestartRecoversClassifierOnlyOnce(t *testing.T) {
	c, p, cfg := setup(t)
	m := []wake.Message{question(5), question(6)}
	s := &classifierStore{p.store, m}
	c.store = s
	job := checkpoint(cfg)
	job.Kind = "group"
	job.Messages = encode(m)
	c.saved.Pending = []binding.Pending{job}
	recovered, answers := 0, 0
	r := runModel(t, c, cfg, func(_ context.Context, id, prompt string, o codex.Options) (codex.Answer, error) {
		if o.Previous != nil {
			recovered++
			if o.Previous.ClientID != job.ClientID || prompt != "" {
				t.Error("wrong reference")
			}
			return codex.Answer{TurnID: job.TurnID, Text: "[[1,2]]"}, nil
		}
		if strings.Count(prompt, "[群聊]") != 2 || !strings.Contains(prompt, "[问题2 source=") {
			t.Error("classifier resubmitted or grouping lost")
		}
		answers++
		return codex.Answer{}, codex.ErrInterrupted
	})
	r.recovering.Wait()
	if recovered != 1 || len(r.pending) != 0 || len(s.items) != 2 {
		t.Fatal("missing original classification", recovered, len(r.pending), len(s.items))
	}
	if err := r.queue.Pause(false); err != nil {
		t.Fatal(err)
	}
	r.queue.Wait()
	if answers != 1 || p.sends != 0 {
		t.Fatal("unexpected submission or publication", answers, p.sends)
	}
}
