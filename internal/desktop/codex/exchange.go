package codex

import (
	"context"
	"crypto/rand"
	"fmt"
)

type Options struct {
	GroupTurn             string // Local group task token, never sent to Codex.
	DeveloperInstructions string
	Settings              Settings

	Previous       *TurnRef // Recovery is read-only.
	Save           func(TurnRef) error
	Mode           func(string)
	Tool           ToolHandler
	HasAttachments func() bool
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
	r := NewRuntime(cfg, nil)
	defer r.Close()
	return r.Ask(ctx, id, text, o)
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
