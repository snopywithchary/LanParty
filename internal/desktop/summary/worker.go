// Package summary runs isolated, explicitly authorised group summary jobs.
// A single worker owns the device slot across all connected groups.
package summary

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
)

// Peer is intentionally separate from the chat and assistant transports.
type Peer interface {
	Worker(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

type Status struct {
	Enabled bool   `json:"enabled"`
	Busy    bool   `json:"busy"`
	Detail  string `json:"detail"`
}

type executor interface {
	check(context.Context) error
	execute(context.Context, batch) (json.RawMessage, error)
}

type room struct {
	peer Peer
}

type Worker struct {
	mu              sync.Mutex
	state           Status
	rooms           map[string]*room
	device          string
	current         string
	cancel          context.CancelFunc
	closed          bool
	changes         chan struct{}
	notify          func()
	done            chan struct{}
	engine          executor
	interval, renew time.Duration
}

var devicePattern = regexp.MustCompile(`^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

func New(dir, device, exe string, changed func()) *Worker {
	return start(device, &runner{base: filepath.Join(dir, "summary-tmp"), manual: exe}, changed, 5*time.Second, 15*time.Second)
}

func start(device string, engine executor, changed func(), interval, renew time.Duration) *Worker {
	w := &Worker{device: device, engine: engine, notify: changed, rooms: make(map[string]*room), changes: make(chan struct{}, 1), done: make(chan struct{}), interval: interval, renew: renew}
	w.state.Detail = "未启用"
	go w.loop()
	return w
}

func (w *Worker) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

func (w *Worker) signal() {
	select {
	case w.changes <- struct{}{}:
	default:
	}
}

// These entry points may run under the manager lock. Only the background
// loop invokes notify, always after dropping our own lock.
func (w *Worker) Set(enabled bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.state.Enabled == enabled {
		return
	}
	w.state.Enabled = enabled
	if enabled {
		w.state.Detail = "正在检测后台摘要能力"
	} else {
		w.state.Detail = "已暂停接单"
		if w.cancel != nil {
			w.cancel()
		}
	}
	w.signal()
}

func (w *Worker) Online(key string, peer Peer) {
	if key == "" || peer == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	if old := w.rooms[key]; old != nil && old.peer == peer {
		return
	}
	if w.current == key && w.cancel != nil {
		w.cancel()
	}
	w.rooms[key] = &room{peer}
	w.signal()
}

func (w *Worker) Offline(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.rooms, key)
	if key != "" && w.current == key && w.cancel != nil {
		w.cancel()
	}
	w.signal()
}

func (w *Worker) Close() {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		w.state.Enabled = false
		if w.cancel != nil {
			w.cancel()
		}
		w.signal()
	}
	w.mu.Unlock()
	<-w.done
}

func (w *Worker) update(detail string, busy bool) {
	w.mu.Lock()
	prev := w.state
	if w.state.Enabled && !w.closed {
		w.state.Detail = detail
	}
	w.state.Busy = busy
	changed := prev != w.state && !w.closed
	w.mu.Unlock()
	if changed && w.notify != nil {
		w.notify()
	}
}

func (w *Worker) begin(key string, r *room) (context.Context, context.CancelFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.state.Enabled || w.closed || w.rooms[key] != r {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.current, w.cancel = key, cancel
	return ctx, func() {
		cancel()
		w.mu.Lock()
		w.current, w.cancel = "", nil
		w.mu.Unlock()
	}
}

func (w *Worker) loop() {
	defer close(w.done)
	if c, ok := w.engine.(*runner); ok {
		_ = c.clean()
	}
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	var checked, retry time.Time
	backoff := 30 * time.Second
	var last string
	for {
		select {
		case <-w.changes:
		case <-ticker.C:
		}
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return
		}
		enabled := w.state.Enabled
		keys := make([]string, 0, len(w.rooms))
		for key := range w.rooms {
			keys = append(keys, key)
		}
		w.mu.Unlock()
		if !enabled || len(keys) == 0 {
			checked, retry = time.Time{}, time.Time{}
			backoff = 30 * time.Second
			if enabled {
				w.update("等待群聊上线", false)
			}
			continue
		}
		if time.Now().Before(retry) {
			continue
		}
		if !devicePattern.MatchString(w.device) {
			w.update("设备标识无效，已停止接单", false)
			continue
		}
		if time.Since(checked) > time.Minute {
			ctx, finish := w.begin("", nil)
			if ctx == nil {
				continue
			}
			err := w.engine.check(ctx)
			cancelled := ctx.Err() != nil
			finish()
			if cancelled {
				continue
			}
			if err != nil {
				retry = time.Now().Add(backoff)
				backoff = min(5*time.Minute, 2*backoff)
				w.update(err.Error(), false)
				continue
			}
			backoff = 30 * time.Second
			checked = time.Now()
			w.update("后台摘要可用", false)
		}
		slices.Sort(keys)
		start, _ := slices.BinarySearch(keys, last)
		if start < len(keys) && keys[start] == last {
			start++
		}
		for i := range keys {
			key := keys[(i+start)%len(keys)]
			w.mu.Lock()
			r := w.rooms[key]
			w.mu.Unlock()
			if r == nil {
				continue
			}
			ctx, finish := w.begin(key, r)
			if ctx == nil {
				break
			}
			accepted, err := w.visit(ctx, r.peer)
			cancelled := ctx.Err() != nil
			finish()
			if cancelled {
				w.update("任务已失效", false)
				break
			}
			if err != nil {
				if accepted {
					w.update("摘要任务失败，请检查隔离能力、登录和额度。", false)
					checked = time.Time{}
					retry = time.Now().Add(backoff)
				} else {
					w.update("后台摘要连接暂不可用", false)
				}
			} else {
				w.update("后台摘要可用", false)
			}
			if accepted {
				last = key
				break
			}
		}
	}
}

type offer struct {
	ID    string `json:"offer"`
	Lease string `json:"lease"`
}

func (w *Worker) request(ctx context.Context, p Peer, op string, fields map[string]any) (json.RawMessage, error) {
	fields["device"] = w.device
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	limited, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err = limited.Err(); err != nil {
		return nil, err
	}
	return p.Worker(limited, op, data)
}

// Server-side reservations are per server. Withdraw availability before
// advertising this device to a different group, including on cancellation.
func (w *Worker) visit(ctx context.Context, p Peer) (bool, error) {
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = w.request(cleanup, p, "worker.heartbeat", map[string]any{"available": false})
	}()
	raw, err := w.request(ctx, p, "worker.heartbeat", map[string]any{"available": true})
	if err != nil {
		return false, err
	}
	var job offer
	if json.Unmarshal(raw, &job) != nil || (job.ID == "") != (job.Lease == "") {
		return false, errors.New("无效的摘要分派")
	}
	if job.ID == "" {
		return false, nil
	}
	key := func() map[string]any { return map[string]any{"id": job.ID, "lease": job.Lease} }
	raw, err = w.request(ctx, p, "job.claim", key())
	if err != nil {
		return true, err
	}
	w.update("正在整理群资料", true)
	data, err := parseBatch(raw, job)
	if err != nil {
		_, _ = w.request(ctx, p, "job.fail", key())
		return true, err
	}
	work, cancel := context.WithTimeout(ctx, 285*time.Second)
	defer cancel()
	finished := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(w.renew)
		defer ticker.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-finished:
				return
			case <-ticker.C:
				if _, err := w.request(work, p, "job.renew", key()); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	result, err := w.engine.execute(work, data)
	// A renewal can fail while the CLI is finishing. Wait for that result
	// before deciding whether the lease still permits submission.
	close(finished)
	<-done
	if work.Err() != nil {
		return true, context.Canceled
	}
	if err == nil {
		err = validate(result, data)
	}
	if err != nil {
		_, _ = w.request(ctx, p, "job.fail", key())
		return true, err
	}
	fields := key()
	fields["result"] = result
	_, err = w.request(ctx, p, "job.complete", fields)
	return true, err
}
