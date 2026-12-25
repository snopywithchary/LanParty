package codex

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Options struct {
	GroupTurn             string // Local group task token, never sent to Codex.
	DeveloperInstructions string
	Settings              Settings
	runtime               *Runtime
	op                    *operation
	Previous              *TurnRef // Recovery may resume a released queue, never submit again.
	Save                  func(TurnRef) error
	Mode                  func(string)
	Tool                  ToolHandler
	HasAttachments        func() bool
	Interval              time.Duration
}

func (o Options) save(ref TurnRef) error {
	if o.Save != nil {
		return o.Save(ref)
	}
	return nil
}

func (o Options) mode(mode string) {
	if o.Mode != nil {
		o.Mode(mode)
	}
}

func (cfg Config) Ask(ctx context.Context, id, text string, o Options) (Answer, error) {
	if o.Tool != nil {
		runtime := NewRuntime(cfg, nil)
		defer runtime.Close()
		return runtime.Ask(ctx, id, text, o)
	}
	if cfg.CWD == "" {
		return Answer{}, ErrProject
	}
	if id == "" || o.Previous == nil && strings.TrimSpace(text) == "" {
		return Answer{}, ErrSession
	}
	if o.Previous != nil && (o.Previous.ThreadID != id || o.Previous.ClientID == "") {
		return Answer{}, ErrMismatch
	}
	var answer Answer
	err := cfg.withServer(ctx, func(call Call) error {
		if _, err := cfg.inspect(ctx, call, id); err != nil {
			return err
		}
		var err error
		answer, err = cfg.exchange(ctx, call, id, text, o)
		return err
	})
	if err != nil {
		return Answer{}, err
	}
	if err := ctx.Err(); err != nil {
		return Answer{}, err
	}
	return answer, nil
}

// Only the exact external-writer error authorizes queueing. In particular,
// unknown RPC failures and lost acknowledgements never choose another route.
func (cfg Config) resume(ctx context.Context, call Call, id string) (string, error) {
	var r struct {
		Thread struct {
			ID, CWD string
			Status  struct{ Type string }
		}
	}
	params := object{"threadId": id, "excludeTurns": true}
	if cfg.DeveloperInstructions != "" {
		params["developerInstructions"] = cfg.DeveloperInstructions
	}
	err := call(ctx, "thread/resume", params, &r)
	if err != nil {
		var rpc *rpcError
		if errors.As(err, &rpc) && rpc.Code == -32600 {
			switch {
			case rpc.Message == "thread "+id+" already has an active writer":
				return "external", nil
			case strings.HasPrefix(rpc.Message, "session "+id+" is archived."):
				return "", ErrArchived
			}
		}
		return "", err
	}
	state := r.Thread.Status.Type
	if r.Thread.ID != id || state != "idle" && state != "active" {
		return "", ErrSession
	}
	if !sameProject(r.Thread.CWD, cfg.CWD) {
		return "", ErrProject
	}
	return state, nil
}

func clientID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Only an explicit response to the submission itself proves no turn started.
var ErrAccountRejected = fmt.Errorf("请求未受理。%w", ErrAccount)

func submissionError(err error) error {
	var remote *rpcError
	if errors.As(err, &remote) && errors.Is(err, ErrAccount) {
		return ErrAccountRejected
	}
	return err
}

// Accept early callbacks for a connection we own. Only expose controls after
// matching the exact user input to a durable turn ID.
func (o Options) listenForTurn() {
	if o.op == nil {
		return
	}
	o.runtime.mu.Lock()
	o.op.direct = true
	o.runtime.mu.Unlock()
}
func (o Options) pin(ref TurnRef, owned bool) error {
	if err := o.save(ref); err != nil {
		return err
	}
	if owned {
		o.bind(ref.TurnID)
		o.mode("direct")
	}
	return nil
}

func submit(ctx context.Context, call Call, text, state string, o Options, ref *TurnRef) error {
	ref.Queued = state != "idle"
	if state != "idle" {
		// Probe support with a read-only request; a failed probe cannot submit.
		var queue struct{ Data []struct{} }
		if err := call(ctx, "thread/queue/list", object{"threadId": ref.ThreadID, "limit": 1}, &queue); err != nil {
			return err
		}
		if queue.Data == nil {
			return ErrUnsupported
		}
	}
	if err := o.save(*ref); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p := object{
		"threadId": ref.ThreadID, "clientUserMessageId": ref.ClientID,
		"input": textInput(text),
	}
	if state == "idle" {
		if o.op != nil {
			if err := o.Settings.apply(p); err != nil {
				return err
			}
			o.listenForTurn()
		}
		var result struct{ Turn struct{ ID string } }
		if err := call(ctx, "turn/start", p, &result); err != nil {
			return submissionError(err)
		}
		if result.Turn.ID == "" {
			return ErrProtocol
		}
		ref.TurnID = result.Turn.ID
		return o.pin(*ref, true)
	}
	var result struct {
		QueuedSubmission struct{ ID, ClientUserMessageID string }
	}
	if err := call(ctx, "thread/queue/add", p, &result); err != nil {
		return submissionError(err)
	}
	if result.QueuedSubmission.ID == "" || result.QueuedSubmission.ClientUserMessageID != ref.ClientID {
		return ErrMismatch
	}
	o.mode("queue")
	return nil
}

func (cfg Config) exchange(ctx context.Context, call Call, id, text string, o Options) (Answer, error) {
	if o.DeveloperInstructions != "" {
		cfg.DeveloperInstructions = o.DeveloperInstructions
	}
	var ref TurnRef
	var state string
	uncertain := o.Previous != nil
	if o.Previous != nil {
		ref = *o.Previous
		if ref.Queued {
			state = "external"
			o.mode("queue")
		}
	} else {
		var err error
		state, err = cfg.resume(ctx, call, id)
		if err != nil {
			return Answer{}, err
		}
		ref = TurnRef{ThreadID: id, ClientID: clientID(), StartedAt: time.Now()}
		if err := submit(ctx, call, text, state, o, &ref); err != nil {
			if !errors.Is(err, ErrTimeout) || o.runtime == nil {
				return Answer{}, err
			}
			uncertain = true
			o.mode("verify")
		}
	}
	owned := state == "idle"
	var actions <-chan control
	var signal <-chan struct{}
	if o.op != nil {
		actions = o.op.actions
		signal = o.op.signal
	}
	if o.Interval <= 0 {
		o.Interval = 500 * time.Millisecond
	}
	retryAt := time.Now().Add(2 * time.Second)
	var failedReads int
	var bound bool
	for {
		answer, err := readTurn(ctx, ref, call, o.HasAttachments)
		if errors.Is(err, ErrTimeout) && ctx.Err() == nil {
			failedReads = min(5, failedReads+1)
			select {
			case <-ctx.Done():
				return Answer{}, ctx.Err()
			case <-time.After(time.Duration(1<<failedReads) * 250 * time.Millisecond):
			}
			continue
		}
		if err != nil {
			return Answer{}, err
		}
		failedReads = 0
		if answer.TurnID == "" && uncertain && time.Now().After(retryAt) {
			if err := confirmInFlight(ctx, ref, call); err != nil {
				return Answer{}, err
			}
		}
		if answer.TurnID != "" && ref.TurnID == "" {
			ref.TurnID = answer.TurnID
			if err := o.pin(ref, owned); err != nil {
				return Answer{}, err
			}
		}
		if answer.Text != "" || answer.AttachmentsOnly {
			return answer, nil
		}
		// Only a matching, still active input can own a queued approval.
		// This does not grant turn controls or change the writer's policy.
		if !owned && !bound && o.GroupTurn != "" && answer.TurnID != "" {
			o.bind(answer.TurnID)
			bound = true
		}
		if state == "external" && ref.TurnID == "" && time.Now().After(retryAt) {
			// The other writer may have quit before consumption. Resume only.
			state, err = cfg.resume(ctx, call, id)
			if err != nil {
				return Answer{}, err
			}
			if state != "external" {
				owned = true
				o.listenForTurn()
				// A released queue has no controllable turn until the first matching read.
				continue
			}
			retryAt = time.Now().Add(3 * time.Second)
		}
		delay := o.Interval
		if state == "idle" && o.op != nil {
			delay = 3 * time.Second
		}
		select {
		case <-ctx.Done():
			return Answer{}, ctx.Err()
		case a := <-actions:
			e := o.act(a, &ref, call)
			a.result <- e
		case <-signal:
		case <-time.After(delay):
		}
	}
}

// No task timeout. If the server has neither the input nor an active turn,
// retain the checkpoint for manual reconciliation instead of starting again.
func confirmInFlight(ctx context.Context, ref TurnRef, call Call) error {
	if ref.Queued {
		params := object{"threadId": ref.ThreadID, "limit": 100}
		seen := map[string]bool{}
		for {
			var page struct {
				Data       []struct{ ClientUserMessageID string }
				NextCursor string
			}
			if err := call(ctx, "thread/queue/list", params, &page); err != nil {
				return err
			}
			for _, item := range page.Data {
				if item.ClientUserMessageID == ref.ClientID {
					return nil
				}
			}
			if page.NextCursor == "" {
				break
			}
			if seen[page.NextCursor] {
				return ErrProtocol
			}
			seen[page.NextCursor] = true
			params["cursor"] = page.NextCursor
		}
	}
	var result struct {
		Thread struct {
			ID     string
			Status struct{ Type string }
		}
	}
	if err := call(ctx, "thread/read", object{"threadId": ref.ThreadID, "includeTurns": false}, &result); err != nil {
		return err
	}
	if result.Thread.ID == ref.ThreadID && result.Thread.Status.Type == "active" {
		return nil
	}
	return ErrUnconfirmed
}
