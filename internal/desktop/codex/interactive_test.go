package codex

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPermissionControls(t *testing.T) {
	for _, stop := range []bool{true, false} {
		cfg := server(t, "permission")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		approvals := make(chan string, 1)
		r := NewRuntime(cfg, func(e Event) {
			if e.Kind == "approval" {
				approvals <- e.ID
			}
		})
		done := make(chan error, 1)
		go func() { _, err := r.Ask(ctx, "branch", "input", Options{}); done <- err }()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-done:
			t.Fatal(err)
		case key := <-approvals:
			if !errors.Is(r.Respond(ctx, key, "always", nil), ErrDecision) {
				t.Fatal("unexpected approval")
			}
			if stop {
				if err := r.Interrupt(ctx); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(<-done, ErrInterrupted) {
					t.Fatal("stop failed")
				}
			} else {
				if err := r.Steer(ctx, "more", nil); err != nil {
					t.Fatal(err)
				}
				if err := r.Respond(ctx, key, "accept", nil); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if !errors.Is(r.Respond(ctx, key, "accept", nil), ErrDecision) {
				t.Fatal("approval replay")
			}
		}
	}
}
