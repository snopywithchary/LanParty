package client

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Follow emits patches for the shared view. Only this ordered stream advances
// the cursor. A send receipt and a later join snapshot may both arrive ahead
// of unread messages.
func (c *Client) Follow(parent context.Context, since string, update func(json.RawMessage)) error {
	cursor := c.initial
	if since != "" {
		var err error
		cursor, err = position(since)
		if err != nil {
			return err
		}
	}
	c.mu.Lock()
	if c.following || c.closed || update == nil {
		c.mu.Unlock()
		return invalid
	}
	ctx, cancel := context.WithCancel(parent)
	c.following, c.cancel = true, cancel
	e := c.current
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		c.cancel, c.following = nil, false
		c.mu.Unlock()
	}()
	for ctx.Err() == nil {
		var err error
		if e == nil {
			var next *Client
			id := c.Identity()
			next, _, err = Join(ctx, id.Origin, id.RoomID, id.Name, &id)
			if err == nil {
				c.mu.Lock()
				if ctx.Err() != nil {
					c.mu.Unlock()
					return nil
				}
				e = next.current
				c.current = e
				c.mu.Unlock()
			}
		}
		if err == nil {
			err = e.subscribe(ctx, &cursor, update)
		}
		if ctx.Err() != nil {
			return nil
		}
		e = nil
		terminal := IsTerminal(err)
		c.mu.Lock()
		c.current = nil
		c.closed = c.closed || terminal
		c.mu.Unlock()
		problem := "正在重新连接…"
		if terminal {
			problem = err.Error()
		}
		update(encode(map[string]any{"online": false, "problem": problem}))
		if terminal {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(1200 * time.Millisecond):
		}
	}
	return nil
}

type event struct {
	Discussion json.RawMessage
	Type       string
	Cursor     string
	Message    json.RawMessage
	Progress   json.RawMessage
	Members    json.RawMessage
}

func (e *endpoint) subscribe(parent context.Context, cursor *int64, update func(json.RawMessage)) error {
	ctx, stop := context.WithCancelCause(parent)
	defer stop(nil)
	dial, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dial, "ws://"+strings.TrimPrefix(e.origin, "http://")+"/v1/events", &websocket.DialOptions{HTTPClient: direct})
	if err != nil {
		return offline
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	packet, nonce, err := e.packet("ws", "subscribe", nil)
	if err != nil {
		return err
	}
	if conn.Write(dial, websocket.MessageText, packet) != nil {
		return offline
	}

	// Read independently of HTTP replay. In particular, a replacement
	// notification must stop an in-flight replay before we attempt any rejoin.
	queue := make(chan event, 128)
	go func() {
		for seq := uint64(1); ; seq++ {
			read := ctx
			if seq == 1 {
				read = dial
			}
			kind, raw, err := conn.Read(read)
			if err != nil || kind != websocket.MessageText {
				stop(offline)
				return
			}
			if seq == 1 {
				cancel()
			}
			value, err := e.open(raw, nonce, seq)
			if err != nil {
				stop(err)
				return
			}
			var ev event
			if json.Unmarshal(value, &ev) != nil {
				stop(offline)
				return
			}
			switch ev.Type {
			case "ended":
				stop(&Error{"ended", "本群已结束。"})
				return
			case "replaced":
				stop(&Error{"replaced", "此群已在另一窗口打开，请在新窗口继续。"})
				return
			}
			if (seq == 1) != (ev.Type == "ready") {
				stop(&Error{"version", "服务器未确认订阅，请核对版本。"})
				return
			}
			select {
			case queue <- ev:
			default:
				stop(offline)
				return
			}
		}
	}()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ping.C:
			check, done := context.WithTimeout(ctx, 8*time.Second)
			err = conn.Ping(check)
			done()
			if err != nil {
				if ctx.Err() != nil {
					return context.Cause(ctx)
				}
				return offline
			}
		case ev := <-queue:
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if err = e.apply(ctx, ev, cursor, update); err != nil {
				if ctx.Err() != nil {
					return context.Cause(ctx)
				}
				return err
			}
		}
	}
}

func messagePosition(raw json.RawMessage) (int64, error) {
	var m struct{ ID, Cursor string }
	if json.Unmarshal(raw, &m) != nil || m.ID == "" {
		return 0, invalid
	}
	return position(m.Cursor)
}

func (e *endpoint) apply(ctx context.Context, ev event, cursor *int64, update func(json.RawMessage)) error {
	switch ev.Type {
	case "ready":
		target, err := position(ev.Cursor)
		if err != nil {
			return err
		}
		if target < *cursor {
			return &Error{"invalid", "群记录已回退，请核对备份后重新加入。"}
		}
		if err = e.replay(ctx, cursor, target, update); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		update(encode(map[string]any{"online": true, "problem": "", "cursor": ev.Cursor, "members": ev.Members, "progress": ev.Progress}))
	case "discussion":
		update(encode(map[string]any{"discussion": ev.Discussion}))
	case "members":
		update(encode(map[string]any{"members": ev.Members, "progress": ev.Progress}))
	case "message":
		n, err := messagePosition(ev.Message)
		if err != nil {
			return err
		}
		if n <= *cursor {
			return nil
		}
		if err = e.replay(ctx, cursor, n-1, update); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		update(encode(map[string]any{"live": true, "messages": []json.RawMessage{ev.Message}, "cursor": strconv.FormatInt(n, 10)}))
		*cursor = n
	default:
		return &Error{"version", "无法识别群服务端事件。"}
	}
	return nil
}

func (e *endpoint) replay(ctx context.Context, cursor *int64, target int64, update func(json.RawMessage)) error {
	for *cursor < target {
		raw, err := e.call(ctx, "poll", encode(map[string]string{"since": strconv.FormatInt(*cursor, 10)}))
		if err != nil {
			return err
		}
		var page struct {
			RoomID   string
			Messages []json.RawMessage
		}
		if json.Unmarshal(raw, &page) != nil || page.RoomID != e.roomID || len(page.Messages) == 0 {
			return offline
		}
		end := *cursor
		count := 0
		for _, msg := range page.Messages {
			seq, err := messagePosition(msg)
			if err != nil || seq != end+1 {
				return offline
			}
			end = seq
			count++
			if end == target {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		update(encode(map[string]any{"messages": page.Messages[:count], "cursor": strconv.FormatInt(end, 10)}))
		*cursor = end
	}
	return nil
}
