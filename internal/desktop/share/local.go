// Package share implements the local commands of one managed Codex thread.
// The desktop accepts one request per authenticated loopback connection.
package share

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"tongpin.local/lan/internal/desktop/protection"
	"tongpin.local/lan/internal/desktop/task"
)

const recordName = "assistant-instance.dat"
const endpoint = "/v1/share"

var (
	missing     = errors.New("未找到本机同频服务，请核对同频是否正在运行和数据目录。")
	damaged     = errors.New("本机同频服务的实例信息无效，请核对当前 Windows 账户和数据目录。")
	refused     = errors.New("本机同频服务拒绝访问，请核对当前实例和访问权限。")
	unreachable = errors.New("无法连接本机同频服务，请检查服务状态和本机网络访问权限。")
	uncertain   = errors.New("未能确认操作结果，请查看同频群消息，勿重复发送。")
	invalid     = errors.New("请检查主动发送参数。")
)

type instance struct{ Address, Token, Proof string }

func record(dir string) (instance, error) {
	path := filepath.Join(dir, recordName)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return instance{}, missing
	}
	if err != nil {
		return instance{}, errors.New("无法读取本机同频服务的实例信息，请检查访问权限。")
	}
	if !info.Mode().IsRegular() || info.Size() > 8192 {
		return instance{}, damaged
	}
	f, err := os.Open(path)
	if err != nil {
		return instance{}, refused
	}
	defer f.Close()
	blob, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(blob) > 8192 {
		return instance{}, damaged
	}
	raw, err := protection.Open(blob)
	if err != nil {
		return instance{}, damaged
	}
	defer clear(raw)
	var saved instance
	if json.Unmarshal(raw, &saved) != nil || len(saved.Token) != 26 || len(saved.Proof) != 26 {
		return instance{}, damaged
	}
	addr, err := netip.ParseAddrPort(saved.Address)
	if err != nil || addr.Addr() != netip.MustParseAddr("127.0.0.1") || addr.Port() < 1024 || addr.String() != saved.Address {
		return instance{}, damaged
	}
	return saved, nil
}

func discover() (instance, string, error) {
	for _, dir := range homes() {
		if !filepath.IsAbs(dir) {
			return instance{}, "", damaged
		}
		info, err := record(dir)
		if !errors.Is(err, missing) {
			return info, dir, err
		}
	}
	return instance{}, "", missing
}

func (s instance) publish(dir string) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	defer clear(raw)
	blob, err := protection.Seal(raw)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "share-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(blob)
	if v := f.Close(); err == nil {
		err = v
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, recordName))
}

type ReadFiles func(context.Context) ([]task.Attachment, error)
type Handler func(context.Context, Request, ReadFiles) (any, error)

type Service struct {
	cancel context.CancelFunc
	server *http.Server
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
	dir    string
	info   instance
}

type reply struct {
	Ready bool
	Value json.RawMessage
	Error string
}

type fileHeader struct {
	Name string
	Size int
}

func receive(ctx context.Context, c *websocket.Conn, count int) ([]task.Attachment, error) {
	if count == 0 {
		return nil, nil
	}
	if err := wsjson.Write(ctx, c, reply{Ready: true}); err != nil {
		return nil, uncertain
	}
	var list []fileHeader
	if err := wsjson.Read(ctx, c, &list); err != nil || len(list) != count {
		return nil, invalid
	}
	files := make([]task.Attachment, 0, count)
	remaining := 50 << 20
	for _, meta := range list {
		if meta.Size < 0 || meta.Size > remaining || len(meta.Name) > 1024 {
			return nil, invalid
		}
		remaining -= meta.Size
		c.SetReadLimit(int64(meta.Size) + 1)
		kind, reader, err := c.Reader(ctx)
		if err != nil || kind != websocket.MessageBinary {
			return nil, invalid
		}
		data := make([]byte, meta.Size)
		if _, err = io.ReadFull(reader, data); err != nil {
			return nil, invalid
		}
		var extra [1]byte
		if n, err := reader.Read(extra[:]); n != 0 || err != io.EOF {
			return nil, invalid
		}
		files = append(files, task.Attachment{Name: meta.Name, Data: data})
	}
	return files, nil
}

// There is no directory, file, general RPC or GUI control endpoint. A fresh
// process secret and the server proof are protected for the current OS user.
func Listen(dir string, handle Handler) (*Service, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	info := instance{Address: ln.Addr().String(), Token: rand.Text(), Proof: rand.Text()}
	if err := info.publish(dir); err != nil {
		_ = ln.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{cancel: cancel, dir: dir, info: info}
	s.server = &http.Server{ReadHeaderTimeout: 4 * time.Second, MaxHeaderBytes: 8192, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.RequestURI != endpoint || r.Host != info.Address || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+info.Token)) != 1 {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.wg.Add(1)
		s.mu.Unlock()
		defer s.wg.Done()
		w.Header().Set("X-Tongpin-Instance", info.Proof)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(128 << 10)
		command, finish := context.WithTimeout(ctx, 4*time.Minute)
		defer finish()
		var req Request
		if wsjson.Read(command, c, &req) != nil || req.validate() != nil {
			_ = wsjson.Write(command, c, reply{Error: invalid.Error()})
			return
		}
		// Once the last input has arrived, the only thing the CLI can do
		// is wait or disconnect. Stop work that has not yet been published
		// when the calling process goes away.
		if req.Count == 0 {
			context.AfterFunc(c.CloseRead(command), finish)
		}
		read := sync.OnceValues(func() ([]task.Attachment, error) {
			files, err := receive(command, c, req.Count)
			if err == nil && req.Count > 0 {
				context.AfterFunc(c.CloseRead(command), finish)
			}
			return files, err
		})
		value, err := handle(command, req, func(op context.Context) ([]task.Attachment, error) {
			if op.Err() != nil {
				return nil, op.Err()
			}
			stop := context.AfterFunc(op, finish)
			defer stop()
			return read()
		})
		var result reply
		if err != nil {
			result.Error = err.Error()
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				result.Error = uncertain.Error()
			}
		} else {
			result.Value, _ = json.Marshal(value)
		}
		_ = wsjson.Write(command, c, result)
	})}
	go s.server.Serve(ln)
	return s, nil
}

func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	_ = s.server.Close()
	s.wg.Wait()
	if v, err := record(s.dir); err == nil && v == s.info {
		_ = os.Remove(filepath.Join(s.dir, recordName))
	}
}

// Do not send an identity, message or document to a proxy, redirect or
// unrelated process listening on a stale port.
func (i instance) dial(ctx context.Context) (*websocket.Conn, error) {
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	handshake, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, res, err := websocket.Dial(handshake, "ws://"+i.Address+endpoint, &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer " + i.Token}}})
	if err != nil {
		if res != nil && res.StatusCode == http.StatusForbidden {
			return nil, refused
		}
		return nil, unreachable
	}
	if res.Header.Get("X-Tongpin-Instance") != i.Proof {
		_ = c.CloseNow()
		return nil, refused
	}
	c.SetReadLimit(128 << 10)
	return c, nil
}
