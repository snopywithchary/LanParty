package window

import (
	"errors"
	"sync/atomic"
	"testing"
)

func TestTrayAndReload(t *testing.T) {
	var stopped bool
	l := New(Snapshot[int]{1, 0}, func() error { stopped = true; return nil })
	first := l.Show()
	if got := <-first; got != (Snapshot[int]{1, 0}) {
		t.Fatal(got)
	}
	l.Hide(first)
	if _, ok := <-first; ok || stopped {
		t.Fatal("hide must only detach the view")
	}
	l.Publish(Snapshot[int]{2, 1})
	l.Publish(Snapshot[int]{3, 2})
	second := l.Show()
	if got := <-second; got != (Snapshot[int]{3, 2}) {
		t.Fatal("lost updates while hidden", got)
	}
	third := l.Show()
	if _, ok := <-second; ok {
		t.Fatal("old view retained")
	}
	l.Hide(second)
	for i := 4; i <= 1000; i++ {
		l.Publish(Snapshot[int]{uint64(i), i - 1})
	}
	l.Publish(Snapshot[int]{4, 3})
	if got := <-third; got != (Snapshot[int]{1000, 999}) {
		t.Fatal("slow view must see latest state", got)
	}
	if err := l.Quit(); err != nil || !stopped {
		t.Fatal(err)
	}
}

func TestQuitReleasesResourcesOnce(t *testing.T) {
	var calls atomic.Int32
	failure := errors.New("checkpoint failed")
	started, release := make(chan struct{}), make(chan struct{})
	l := New(Snapshot[int]{}, func() error {
		calls.Add(1)
		close(started)
		<-release
		return failure
	})
	view := l.Show()
	result := make(chan error, 2)
	go func() { result <- l.Quit() }()
	<-started
	go func() { result <- l.Quit() }()
	l.Publish(Snapshot[int]{1, 2})
	if _, ok := <-view; ok || l.Show() != nil {
		t.Fatal("view survived shutdown")
	}
	close(release)
	if <-result != failure || <-result != failure || calls.Load() != 1 {
		t.Fatal("shutdown result is not shared")
	}
}
