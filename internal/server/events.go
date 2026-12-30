package server

import (
	"context"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"tongpin.local/lan/internal/protocol"
	"tongpin.local/lan/internal/server/store"
)

func (s *Server) attach(ctx context.Context, req *protocol.Request) (*stream, func(), error) {
	r, err := s.room(ctx, req.RoomID)
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.group.Ended {
		return nil, nil, store.ErrEnded
	}
	p := r.people[req.MemberID]
	if p == nil {
		return nil, nil, errOffline
	}
	if p.stream != nil {
		p.stream.stop <- event{Type: "replaced"}
		p.detach()
		r.dropBot(p)
	}
	sub := &stream{events: make(chan event, 128), stop: make(chan event, 1),
		stopWorker: func() { s.scheduler.Disconnect(req.RoomID, req.MemberID) }}
	p.stream = sub
	sub.events <- event{Type: "ready", Cursor: cursor(r.seq), Members: r.roster(), Progress: r.progressSnapshot()}
	return sub, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if p.stream == sub {
			p.detach()
			r.dropBot(p)
			p.seen = time.Now()
		}
	}, nil
}

func (s *Server) subscribe(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(128 << 10)
	auth, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	kind, body, err := conn.Read(auth)
	cancel()
	if err != nil || kind != websocket.MessageText {
		return
	}
	req, err := s.box.Open(body, "ws")
	if err != nil {
		return
	}
	ctx := conn.CloseRead(r.Context())
	write := func(value any, err error) error {
		code, msg := failure(err)
		raw, e := req.Seal(value, code, msg)
		if e != nil {
			return e
		}
		send, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		return conn.Write(send, websocket.MessageText, raw)
	}
	sub, release, err := s.attach(ctx, req)
	if err != nil {
		_ = write(nil, err)
		return
	}
	defer release()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case terminal, ok := <-sub.stop:
			if ok {
				_ = write(terminal, nil)
			}
			return
		case <-ping.C:
			check, cancel := context.WithTimeout(ctx, 8*time.Second)
			err := conn.Ping(check)
			cancel()
			if err != nil {
				return
			}
		case e := <-sub.events:
			if write(e, nil) != nil || e.Type == "ended" {
				return
			}
		}
	}
}
