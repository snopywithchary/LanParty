package client

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/text/unicode/norm"
)

// Identity stays on the desktop. Only the separate initial snapshot and
// subsequent public patches belong in the shared UI.
type Identity struct {
	Origin   string `json:"origin"`
	ServerID string `json:"serverId"`
	RoomID   string `json:"roomId"`
	Name     string `json:"name"`
	Secret   string `json:"secret"`
}

type Client struct {
	id        Identity
	initial   int64
	mu        sync.Mutex
	current   *endpoint
	following bool
	cancel    context.CancelFunc
	closed    bool
}

func (c *Client) Identity() Identity {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.id
}

var roomPattern = regexp.MustCompile("^[1-9][0-9]{9}$")

func encode(value any) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func position(cursor string) (int64, error) {
	n, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != cursor {
		return 0, invalid
	}
	return n, nil
}

func Create(ctx context.Context, origin, name, title string) (*Client, json.RawMessage, error) {
	secret, err := NewSecret()
	if err != nil {
		return nil, nil, err
	}
	id := Identity{Origin: origin, Name: norm.NFC.String(strings.TrimSpace(name)), Secret: secret}
	e, err := connect(ctx, &id)
	if err != nil {
		return nil, nil, err
	}
	title = strings.TrimSpace(title)
	out, err := e.call(ctx, "create", encode(map[string]string{"name": id.Name, "title": title}))
	if err != nil {
		return nil, nil, err
	}
	var ack struct{ RoomID string }
	if json.Unmarshal(out, &ack) != nil || !roomPattern.MatchString(ack.RoomID) {
		return nil, nil, unknown
	}
	id.RoomID = ack.RoomID
	e.roomID = ack.RoomID
	// create already joins the owner. A second round trip here could lose
	// the only owner key after the creation was durably acknowledged.
	uid, _ := MemberID(id.Secret)
	me := map[string]any{"name": id.Name, "uid": uid, "role": "human", "owner": true}
	initial := encode(map[string]any{"roomId": id.RoomID, "uid": uid, "me": id.Name, "owner": true, "title": title, "cursor": "0",
		"messages": []any{}, "members": []any{me}, "online": false, "problem": "正在同步群消息…"})
	return &Client{id: id, current: e}, initial, nil
}

func Join(ctx context.Context, origin, roomID, name string, saved *Identity) (*Client, json.RawMessage, error) {
	return join(ctx, origin, roomID, name, saved, "")
}

// RecoverHost uses the same pinned endpoint for the read-only check and join.
// An older server that cannot validate the source must not silently join.
func RecoverHost(ctx context.Context, saved Identity, source string) (*Client, json.RawMessage, error) {
	if source == "" || saved.Secret == "" || saved.ServerID == "" {
		return nil, nil, forbidden
	}
	return join(ctx, saved.Origin, saved.RoomID, saved.Name, &saved, source)
}

func join(ctx context.Context, origin, roomID, name string, saved *Identity, hostSource string) (*Client, json.RawMessage, error) {
	if !roomPattern.MatchString(roomID) {
		return nil, nil, &Error{"invalid", "请输入 10 位群号。"}
	}
	id := Identity{Origin: origin, RoomID: roomID, Name: norm.NFC.String(strings.TrimSpace(name))}
	if saved != nil {
		if saved.RoomID != roomID || saved.ServerID == "" {
			return nil, nil, forbidden
		}
		id.Secret, id.ServerID = saved.Secret, saved.ServerID
	} else {
		var err error
		id.Secret, err = NewSecret()
		if err != nil {
			return nil, nil, err
		}
	}
	e, err := connect(ctx, &id)
	if err != nil {
		return nil, nil, err
	}
	if hostSource != "" {
		check, err := e.call(ctx, "owner.verifySource", encode(map[string]string{"source": hostSource}))
		var confirmed bool
		if err != nil || json.Unmarshal(check, &confirmed) != nil || !confirmed {
			return nil, nil, errors.New("无法核验旧群来源和群主身份，请核对新群号、原账户及服务端版本。")
		}
	}
	raw, err := e.call(ctx, "join", encode(map[string]string{"name": id.Name}))
	if err != nil {
		return nil, nil, err
	}
	var page struct {
		RoomID, Me, UID, Cursor string
		Owner                   bool
	}
	uid, _ := MemberID(id.Secret)
	if json.Unmarshal(raw, &page) != nil || page.RoomID != roomID || page.UID != uid || page.Me != id.Name || (hostSource != "" && !page.Owner) {
		return nil, nil, offline
	}
	n, err := position(page.Cursor)
	if err != nil {
		return nil, nil, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, nil, offline
	}
	fields["online"] = json.RawMessage("false")
	fields["problem"] = encode("正在同步群消息…")
	return &Client{id: id, initial: n, current: e}, encode(fields), nil
}

// Call accepts only the shared frontend's operations. Neither the destination
// nor the authenticated room and sender can be supplied through data.
func (c *Client) Call(ctx context.Context, action string, data json.RawMessage) (json.RawMessage, error) {
	switch action {
	case "rename", "discussion.get", "discussion.set", "discussion.state", "poll", "send", "receipt", "leave", "endRoom",
		"fileStart", "filePut", "fileDrop", "fileGet",
		"history.search", "history.facets", "history.locate", "history.progress", "context.get",
		"knowledge.search", "knowledge.review", "summary.get", "summary.request":
	default:
		return nil, invalid
	}
	var fields map[string]json.RawMessage
	if data != nil && json.Unmarshal(data, &fields) != nil {
		return nil, invalid
	}
	for name := range fields {
		if strings.EqualFold(name, "asBot") || strings.EqualFold(name, "version") {
			return nil, invalid
		}
	}
	c.mu.Lock()
	e := c.current
	c.mu.Unlock()
	if e == nil {
		return nil, offline
	}
	value, err := e.call(ctx, action, data)
	if err == nil && action == "rename" {
		var name string
		if json.Unmarshal(value, &name) != nil || name == "" {
			return nil, invalid
		}
		c.mu.Lock()
		c.id.Name = name
		c.mu.Unlock()
	}
	var code *Error
	if action == "send" && errors.As(err, &code) && code.Code == "unknown" {
		return e.resolveReceipt(ctx, data)
	}
	if err == nil && (action == "leave" || action == "endRoom") {
		c.mu.Lock()
		c.closed = true
		c.current = nil
		if c.cancel != nil {
			c.cancel()
		}
		c.mu.Unlock()
	}
	return value, err
}

// Assistant is only called by the local controller. Every request is scoped
// to the registered version. An ambiguous send is reconciled by the caller.
func (c *Client) Assistant(ctx context.Context, version, action string, data json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if version == "" || json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil, invalid
	}
	switch action {
	case "bot", "bot.busy", "bot.progress":
	case "send", "receipt", "fileStart", "filePut", "fileDrop", "fileGet", "context.get":
		fields["asBot"] = encode(true)
	default:
		return nil, invalid
	}
	fields["version"] = encode(version)
	c.mu.Lock()
	e := c.current
	c.mu.Unlock()
	if e == nil {
		return nil, offline
	}
	return e.call(ctx, action, encode(fields))
}

// An acknowledgement can be lost even when the attempted send was rejected
// for reusing an older request ID. Never present that old post as a success.
func (e *endpoint) resolveReceipt(ctx context.Context, data json.RawMessage) (json.RawMessage, error) {
	var sent struct {
		RequestID, Text, ReplyTo string
		Files                    []string
	}
	if json.Unmarshal(data, &sent) != nil || sent.RequestID == "" {
		return nil, unknown
	}
	raw, err := e.call(ctx, "receipt", encode(map[string]string{"requestId": sent.RequestID}))
	var found struct {
		ID, RequestID, Text, ReplyTo string
		Files                        []struct{ ID string }
	}
	if err != nil || json.Unmarshal(raw, &found) != nil || found.ID == "" || found.RequestID != sent.RequestID {
		return nil, unknown
	}
	if found.Text != strings.TrimSpace(sent.Text) || found.ReplyTo != sent.ReplyTo || len(found.Files) != len(sent.Files) {
		return nil, &Error{"conflict", "此请求编号已有不同内容，原消息未修改。"}
	}
	for i, id := range sent.Files {
		// A fresh upload ID can alias the original bytes. The receipt alone
		// cannot distinguish such an alias from a different attachment.
		if found.Files[i].ID != id {
			return nil, unknown
		}
	}
	return raw, nil
}
