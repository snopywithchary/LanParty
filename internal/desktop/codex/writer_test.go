package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Simulate a retiring local ACP process that still holds the writer.
func closingWriter(t *testing.T, id string) func() {
	t.Helper()
	started, finish, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	owner := &connection{writerID: id, close: func() { close(started); <-finish }}
	go func() { owner.Close(); close(closed) }()
	<-started
	release := sync.OnceFunc(func() { close(finish); <-closed })
	t.Cleanup(release)
	return release
}

func TestWaitForWriterReleaseScopeAndCancellation(t *testing.T) {
	release := closingWriter(t, "one")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := waitForWriterRelease(ctx, "other"); err != nil {
		t.Fatal("unrelated thread blocked", err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	if err := waitForWriterRelease(ctx, "one"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("wait did not honor cancellation", err)
	}
	release()
	if _, ok := releasingWriters.Load("one"); ok {
		t.Fatal("stale release record")
	}
}

func TestResumeRetriesOnceAfterTrackedRelease(t *testing.T) {
	cfg := server(t, "writer-release")
	busy := filepath.Join(cfg.CWD, "branch-0", "writer-busy")
	if err := os.WriteFile(busy, nil, 0600); err != nil {
		t.Fatal(err)
	}
	release := closingWriter(t, "branch")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- cfg.withACP(ctx, func(a *acpSession, c *connection) error {
			return a.setup(ctx, c, "branch")
		})
	}()
	for {
		data, _ := os.ReadFile(filepath.Join(cfg.CWD, "trace"))
		if strings.Contains(string(data), "session/resume") {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("resume ended before release: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case err := <-done:
		t.Fatalf("did not wait for release: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := os.Remove(busy); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if trace := methods(t, cfg); strings.Count(trace, "session/resume") != 2 || strings.Contains(trace, "session/new") || strings.Contains(trace, "session/prompt") {
		t.Fatal(trace)
	}
}
