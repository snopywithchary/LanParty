// Package window connects one replaceable view to the running desktop.
package window

import "sync"

// Snapshot is the complete, immutable view state, not a stream of chat events.
// Revisions belong to the desktop session and increase across view reloads.
type Snapshot[T any] struct {
	Revision uint64
	State    T
}

type Lifecycle[T any] struct {
	mu       sync.Mutex
	latest   Snapshot[T]
	view     chan Snapshot[T]
	stopped  bool
	shutdown func() error
}

// New takes ownership of the desktop's shutdown operation. The caller keeps
// receiving group events and publishing snapshots even with no view attached.
func New[T any](initial Snapshot[T], shutdown func() error) *Lifecycle[T] {
	l := &Lifecycle[T]{latest: initial}
	l.shutdown = sync.OnceValue(func() error {
		l.mu.Lock()
		l.stopped = true
		l.detach()
		l.mu.Unlock()
		return shutdown()
	})
	return l
}

// Show atomically subscribes and supplies the current state. A reload replaces
// the previous subscription. A nil result means the desktop has already quit.
func (l *Lifecycle[T]) Show() <-chan Snapshot[T] {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return nil
	}
	l.detach()
	l.view = make(chan Snapshot[T], 1)
	l.view <- l.latest
	return l.view
}

// Hide drops only the calling view. Late close events from a replaced view
// cannot disconnect its successor.
func (l *Lifecycle[T]) Hide(view <-chan Snapshot[T]) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.view == view {
		l.detach()
	}
}

func (l *Lifecycle[T]) detach() {
	if l.view != nil {
		close(l.view)
		// Discard any snapshot still waiting for the old view.
		<-l.view
		l.view = nil
	}
}

// Publish never blocks desktop work on a slow or hidden WebView.
func (l *Lifecycle[T]) Publish(next Snapshot[T]) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped || next.Revision <= l.latest.Revision {
		return
	}
	l.latest = next
	if l.view != nil {
		select {
		case <-l.view:
		default:
		}
		l.view <- next
	}
}

// Quit closes the view and awaits the same shutdown result for every caller.
func (l *Lifecycle[T]) Quit() error { return l.shutdown() }
