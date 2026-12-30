package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/archive"
	"tongpin.local/lan/internal/server/files"
	"tongpin.local/lan/internal/server/store"
)

type Server struct {
	db        *store.Store
	files     *files.Manager
	index     *archive.Index
	scheduler *store.Scheduler
	box       *protocol.Box
	address   string
	assets    fs.FS
	rooms     sync.Map // group ID -> *room
	sockets   sync.WaitGroup
}

func New(db *store.Store, address string, assets fs.FS) (*Server, error) {
	for name := range types {
		if _, err := fs.Stat(assets, name); err != nil {
			return nil, errors.New("缺少网页资源，请先运行 node build.mjs --go-server")
		}
	}
	b, err := protocol.NewBox()
	if err != nil {
		return nil, err
	}
	s := newServer(db)
	s.box, s.address, s.assets = b, address, assets
	return s, nil
}

func newServer(db *store.Store) *Server {
	return &Server{db: db, files: files.New(db), index: archive.New(db), scheduler: store.NewScheduler(db)}
}

// Serve owns both HTTP and upgraded connections. Close them before the caller
// releases the database or the directory lock.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	base, cancel := context.WithCancel(ctx)
	defer cancel()
	h := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return base }}
	done := make(chan error, 1)
	go func() { done <- h.Serve(listener) }()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var err error
	for {
		select {
		case <-base.Done():
		case err = <-done:
		case now := <-ticker.C:
			s.tick(base, now)
			continue
		}
		break
	}
	cancel()
	shutdown, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	if e := h.Shutdown(shutdown); e != nil {
		h.Close()
		return e
	}
	s.sockets.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

var types = map[string]string{
	"index.html": "text/html", "diagram.html": "text/html", "client.js": "text/javascript",
	"diagram.js": "text/javascript", "mark.svg": "image/svg+xml", "style.css": "text/css",
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	file := strings.TrimPrefix(r.URL.Path, "/")
	if file == "" {
		file = "index.html"
	}
	var release string
	if _, external := s.assets.(*Web); external && strings.HasPrefix(file, "ui/") {
		release, file, _ = strings.Cut(strings.TrimPrefix(file, "ui/"), "/")
		if len(release) != 64 {
			http.NotFound(w, r)
			return
		}
	}
	typ, ok := types[file]
	if !ok {
		http.NotFound(w, r)
		return
	}
	var raw []byte
	var err error
	if web, ok := s.assets.(*Web); ok {
		raw, err = web.asset(file, release)
	} else {
		raw, err = fs.ReadFile(s.assets, file)
	}
	if err != nil {
		http.Error(w, "网页资源缺失、损坏或版本不兼容，请检查发布包后刷新。", http.StatusServiceUnavailable)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; img-src 'self' data: blob:; script-src 'self'; connect-src 'self' ws://"+s.address+"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if file == "diagram.html" {
		hdr.Del("X-Frame-Options")
		hdr.Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; frame-ancestors 'self'; script-src 'self'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'")
	}
	hdr.Set("Content-Type", typ+"; charset=utf-8")
	w.Write(raw)
}

func LocalIPv4(ip netip.Addr) bool {
	return ip.Is4() && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Frame-Options", "DENY")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("Cache-Control", "no-store")
	ip, err := netip.ParseAddrPort(r.RemoteAddr)
	origin := r.Header.Get("Origin")
	if err != nil || !LocalIPv4(ip.Addr().Unmap()) || r.Host != s.address || len(r.Header.Values("Origin")) > 1 || (origin != "" && origin != "http://"+s.address) {
		w.WriteHeader(403)
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/v1/info":
		hdr.Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"version": protocol.Version, "serverId": s.db.ServerID(), "publicKey": s.box.PublicKey(), "time": time.Now().UnixMilli()})
	case r.Method == "GET" && r.URL.Path == "/v1/events":
		s.sockets.Add(1)
		defer s.sockets.Done()
		s.subscribe(w, r)
	case r.Method == "POST" && r.URL.Path == "/v1/rpc":
		typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || typ != "application/json" {
			w.WriteHeader(415)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.MaxHTTPPacket))
		if err != nil {
			w.WriteHeader(400)
			return
		}
		req, err := s.box.Open(body, "http")
		if err != nil {
			w.WriteHeader(403)
			return
		}
		// The first search after restart may need to rebuild a whole group's
		// in-memory index. Other calls retain the normal short deadline.
		ctx := r.Context()
		if req.Action == "history.search" || req.Action == "history.facets" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(125 * time.Second))
		}
		value, err := s.httpCall(ctx, r.Header, req)
		code, message := failure(err)
		raw, err := req.Seal(value, code, message)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		hdr.Set("Content-Type", "application/json")
		w.Write(raw)
	case r.Method == "GET":
		s.static(w, r)
	default:
		http.NotFound(w, r)
	}
}

// Keep the browser surface human-only. Browser headers are not credentials:
// native clients must still authenticate and can control only their own bot.
func (s *Server) httpCall(ctx context.Context, headers http.Header, req *protocol.Request) (any, error) {
	if headers.Get("Origin") != "" || headers.Get("Sec-Fetch-Site") != "" {
		switch req.Action {
		case "bot", "bot.busy", "bot.progress", "worker.heartbeat", "job.claim", "job.renew", "job.complete", "job.fail":
			return nil, store.ErrForbidden
		case "operation.status", "send", "receipt", "fileStart", "filePut", "fileDrop", "fileGet", "context.get":
			var flags struct{ AsBot bool }
			if len(req.Data) > 0 && json.Unmarshal(req.Data, &flags) != nil {
				return nil, store.ErrInvalid
			}
			if flags.AsBot {
				return nil, store.ErrForbidden
			}
		}
	}
	return s.dispatch(ctx, req)
}

func (s *Server) tick(ctx context.Context, now time.Time) {
	s.expire(now)
	s.files.Expire(now)
	s.scheduler.Expire(now)
	s.rooms.Range(func(k, v any) bool {
		r := v.(*room)
		r.mu.Lock()
		active := !r.group.Ended && len(r.people) > 0
		if !active {
			s.index.Forget(k.(string))
		}
		r.mu.Unlock()
		if active {
			if err := s.scheduler.Tick(ctx, k.(string)); err != nil && ctx.Err() == nil {
				log.Print("群摘要调度检查失败，将在下次检查时重试")
			}
		}
		return ctx.Err() == nil
	})
}

func failure(err error) (string, string) {
	var fileErr files.Error
	switch {
	case err == nil:
		return "", ""
	case errors.As(err, &fileErr):
		return "invalid", fileErr.Error()
	case errors.Is(err, store.ErrFileQuota):
		return "quota", "群附件已达到容量或数量上限。"
	case errors.Is(err, errLease):
		return "conflict", "摘要任务已失效或已改派。"
	case errors.Is(err, errReview):
		return "conflict", "知识条目状态已更改，请刷新后再审核。"
	case errors.Is(err, errBinding):
		return "conflict", "助手名片或唤醒权限已变更，请重新绑定助手。"
	case errors.Is(err, errTaken):
		return "taken", "该昵称已经在线，请换一个昵称。"
	case errors.Is(err, errFull):
		return "full", "本群在线人数已达 48 人。"
	case errors.Is(err, errFast):
		return "rate", "发送过于频繁，请稍后再试。"
	case errors.Is(err, errOffline):
		return "offline", "尚未入群或连接已过期，请重新加入。"
	case errors.Is(err, store.ErrConflict):
		return "conflict", "此请求编号已有不同内容，原消息未修改。"
	case errors.Is(err, store.ErrMissing):
		return "missing", "群、来源消息或文件不存在。"
	case errors.Is(err, store.ErrForbidden):
		return "forbidden", "当前身份没有操作权限。"
	case errors.Is(err, store.ErrEnded):
		return "ended", "该群已结束。"
	case errors.Is(err, store.ErrInvalid):
		return "invalid", "请检查输入格式和引用来源。"
	default:
		return "unknown", "操作结果待核对，请勿重复提交。"
	}
}
