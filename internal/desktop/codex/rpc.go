package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"tongpin.local/lan/internal/desktop/cli"
)

var (
	ErrArchived     = errors.New("助手绑定的会话已归档。请先在 Codex 中取消归档，再点「恢复队列」，无需重发。")
	ErrAccount      = errors.New("Codex 登录失效或额度不足，请检查账户后恢复队列。")
	ErrUnconfirmed  = errors.New("未匹配到原始输入，已保留记录供核对。")
	ErrUnavailable  = errors.New("无法启动 ACP，请检查 CLI 和项目目录")
	ErrDisconnected = errors.New("ACP 已断开，本次不自动重投")
	ErrProtocol     = errors.New("ACP 响应异常，本次不自动重投")
	ErrUnsupported  = errors.New("当前适配器缺少所需的 ACP 能力，请检查版本")
	ErrWriterBusy   = errors.New("会话被占用，本次消息尚未发送，队列已暂停。请在 ChatGPT Desktop、终端或 IDE 中关闭该会话，释放后点「重试原会话」。")
	ErrRequest      = errors.New("ACP 请求失败，请检查会话与登录状态")
	ErrTimeout      = errors.New("ACP 请求超时，本次不自动重投")
)

// Raw server messages can include paths or private text. Only expose the category.
type rpcError struct {
	Code    int
	Message string
	Data    json.RawMessage
}

func (e *rpcError) Error() string { return e.Unwrap().Error() }
func accountError(message string) bool {
	text := strings.ToLower(message)
	for _, v := range []string{"usage limit", "usage_limit", "usagelimit", "insufficient_quota", "quota exceeded", "not logged in", "authentication required", "unauthorized", "login required", "token_expired", "rate_limit_exceeded"} {
		if strings.Contains(text, v) {
			return true
		}
	}
	return false
}

func (e *rpcError) Unwrap() error {
	if e.Code == -32600 {
		var data struct{ Reason string }
		if json.Unmarshal(e.Data, &data) == nil && data.Reason == "thread_active_writer" {
			return ErrWriterBusy
		}
	}
	if accountError(e.Message) {
		return ErrAccount
	}
	if e.Code == -32601 || e.Code == -32602 {
		return ErrUnsupported
	}
	return ErrRequest
}

type Config struct {
	ManagedID             string // Only from the local binding, never from the source picker.
	ACP                   *Adapter
	Exe                   string // Absolute executable resolved by the platform CLI package.
	CWD                   string
	GroupTools            []object
	DeveloperInstructions string
}

type object = map[string]any

func rpcTimeout(method string) time.Duration {
	if method == "initialize" || method == "_session/read" {
		return time.Minute
	}
	return 20 * time.Second
}

// A connection owns one reader and one writer. An RPC deadline only removes
// its waiter. The next reply can still be correlated after a late response.
type frame struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  *rpcError
}

type outgoing struct {
	ctx   context.Context
	value object
	ack   chan error
}

type connection struct {
	mu       sync.Mutex
	seq      int
	wait     map[int]chan frame
	done     chan struct{}
	err      error
	stop     sync.Once
	writes   chan outgoing
	handler  func(*connection, frame) bool
	close    func()
	writerID string // Set only after session setup acquired this thread.
}

func (s *connection) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
		close(s.done)
	}
}

func (s *connection) writer(w io.Writer) {
	enc := json.NewEncoder(w)
	for {
		select {
		case <-s.done:
			return
		case msg := <-s.writes:
			if err := msg.ctx.Err(); err != nil {
				msg.ack <- err
				continue
			}
			if enc.Encode(msg.value) != nil {
				s.fail(ErrDisconnected)
				return
			}
			msg.ack <- nil
		}
	}
}

func (s *connection) write(ctx context.Context, v object) error {
	v["jsonrpc"] = "2.0"
	msg := outgoing{ctx, v, make(chan error, 1)}
	select {
	case <-s.done:
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	case s.writes <- msg:
	}
	select {
	case err := <-msg.ack:
		return err
	case <-s.done:
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *connection) rejectRequest(f frame) {
	if len(f.ID) == 0 || string(f.ID) == "null" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.write(ctx, object{"id": f.ID, "error": object{"code": -32601, "message": "Unsupported interactive request"}}); err != nil {
		s.fail(ErrDisconnected)
	}
}

func (s *connection) reader(r io.Reader) {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), 64<<20)
	for lines.Scan() {
		var f frame
		if json.Unmarshal(lines.Bytes(), &f) != nil {
			s.fail(ErrProtocol)
			return
		}
		if f.Method != "" {
			if s.handler != nil && s.handler(s, f) {
				continue
			}
			s.rejectRequest(f)
			continue
		}
		id, err := strconv.Atoi(string(f.ID))
		s.mu.Lock()
		ch := s.wait[id]
		valid := err == nil && id > 0 && id <= s.seq
		delete(s.wait, id)
		s.mu.Unlock()
		if !valid {
			s.fail(ErrProtocol)
			return
		}
		if ch != nil {
			ch <- f
		}
	}
	if lines.Err() != nil {
		s.fail(ErrProtocol)
	} else {
		s.fail(ErrDisconnected)
	}
}

func (s *connection) call(parent context.Context, method string, params, dst any) (err error) {
	if err = parent.Err(); err != nil {
		return err
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if method == "session/prompt" {
		ctx, cancel = context.WithCancel(parent)
	} else {
		timeout := rpcTimeout(method)
		if strings.HasPrefix(method, "session/") {
			timeout = time.Minute
		}
		ctx, cancel = context.WithTimeout(parent, timeout)
	}
	defer cancel()
	ch := make(chan frame, 1)
	s.mu.Lock()
	s.seq++
	id := s.seq
	s.wait[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.wait, id)
		s.mu.Unlock()
		if parent.Err() != nil {
			err = parent.Err()
		} else if ctx.Err() != nil {
			err = ErrTimeout
		}
	}()
	if err = s.write(ctx, object{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	var f frame
	select {
	case f = <-ch:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		select {
		case f = <-ch:
		default:
			return s.err
		}
	}
	if f.Error != nil {
		if len(f.Result) > 0 {
			return ErrProtocol
		}
		return f.Error
	}
	if len(f.Result) == 0 || f.Result[0] != '{' || json.Unmarshal(f.Result, dst) != nil {
		return ErrProtocol
	}
	return nil
}

// A session has one writer. Only track our own shutdown, never wait for
// another application's lifetime or delay unrelated sessions.
var releasingWriters sync.Map // thread ID -> chan struct{}

func (s *connection) Close() {
	s.stop.Do(func() {
		if id := s.writerID; id != "" {
			done := make(chan struct{})
			releasingWriters.Store(id, done)
			defer releasingWriters.CompareAndDelete(id, done)
			defer close(done)
		}
		s.close()
	})
}

func waitForWriterRelease(ctx context.Context, id string) error {
	if done, ok := releasingWriters.Load(id); ok {
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-done.(chan struct{}):
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

func (cfg Config) launch(cmd *exec.Cmd, handler func(*connection, frame) bool) (*connection, error) {
	cmd.Dir = cfg.CWD
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, ErrUnavailable
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, ErrUnavailable
	}
	proc, err := cli.Start(cmd)
	if err != nil {
		in.Close()
		out.Close()
		return nil, ErrUnavailable
	}
	s := &connection{wait: make(map[int]chan frame), done: make(chan struct{}), writes: make(chan outgoing), handler: handler}
	exited := make(chan struct{})
	go s.writer(in)
	go func() { defer close(exited); s.reader(out) }()
	s.close = func() {
		// Only a connection owner can retire the child. Leave stdout open
		// until its final notifications have been drained.
		s.fail(ErrDisconnected)
		timer := time.AfterFunc(2*time.Second, func() { _ = proc.Kill() })
		defer timer.Stop()
		_ = in.Close()
		<-exited
		_ = out.Close()
		_ = proc.Wait()
	}
	return s, nil
}
