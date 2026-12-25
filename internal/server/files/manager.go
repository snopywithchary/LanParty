// Package files stages group uploads until the message transaction commits.
// The caller authenticates the member before passing the group and member IDs.
package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"
	"tongpin.local/lan/internal/server/store"
)

const (
	chunk          = 256 << 10
	maxMessage     = 50 << 20
	idle           = 30 * time.Minute
	maxStagedBytes = 1 << 30
	maxStagedFiles = 2048
)

// Error contains a user-facing validation message, never an underlying I/O error.
type Error string

func (e Error) Error() string { return string(e) }

var (
	invalidName = regexp.MustCompile(`[\x00-\x1f\x7f<>:"|?*\x{202a}-\x{202e}\x{2066}-\x{2069}]`)
	reserved    = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\.|$)`)
	fileID      = regexp.MustCompile(`^[a-zA-Z0-9_-]{22}$`)
	encoding    = base64.RawURLEncoding.Strict()
)

func displayName(input string) (string, error) {
	if len(input) > 4*4096 || len(utf16.Encode([]rune(input))) > 4096 {
		return "", Error("附件名称无效。")
	}
	base := input[strings.LastIndexAny(input, "/\\")+1:]
	name := invalidName.ReplaceAllString(norm.NFC.String(base), "_")
	name = strings.TrimRight(strings.TrimSpace(name), ". ")
	if name == "" {
		return "", Error("附件名称无效。")
	}
	if reserved.MatchString(name) {
		name = "_" + name
	}
	if len(name) > 220 {
		return "", Error("附件名称过长，请缩短后再发送。")
	}
	return name, nil
}

func contentType(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	default:
		return "application/octet-stream"
	}
}

type upload struct {
	group, owner, name string
	size               int
	touched            time.Time
	parts              [][]byte
}

type archive interface {
	Usage(context.Context, string) (int64, int64, error)
	LoadAttachment(ctx context.Context, group, id, owner string) (store.Attachment, error)
}

type Manager struct {
	db        archive
	mu        sync.Mutex
	pending   map[string]*upload
	reserved  int64
	downloads sync.Mutex
	last      download
}

const reuseWindow = time.Minute

type download struct {
	group, id string
	touched   time.Time
	data      []byte
}

// Published files are immutable. Reuse at most one large object (50 MiB)
// between chunk requests. Only the download path may use this cache; Resolve
// must still check ownership at the store. Membership is checked by the caller.
func (m *Manager) downloadPart(ctx context.Context, group, id string, index int) ([]byte, error) {
	m.downloads.Lock()
	defer m.downloads.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if index < 0 || index >= maxMessage/chunk {
		return nil, Error("附件分块编号无效。")
	}
	data := m.last.data
	if m.last.group != group || m.last.id != id || time.Since(m.last.touched) > reuseWindow {
		f, err := m.db.LoadAttachment(ctx, group, id, "")
		if err != nil {
			return nil, err
		}
		data = f.Data
	}
	n, err := partSize(len(data), index)
	if err != nil {
		return nil, err
	}
	if len(data) > chunk && len(data) <= maxMessage {
		m.last = download{group: group, id: id, data: data, touched: time.Now()}
	}
	start := index * chunk
	return data[start : start+n], nil
}

func New(db *store.Store) *Manager {
	return &Manager{db: db, pending: make(map[string]*upload)}
}

func (m *Manager) remove(id string, u *upload) {
	delete(m.pending, id)
	m.reserved -= int64(u.size)
}

func (m *Manager) Expire(now time.Time) {
	m.downloads.Lock()
	if now.Sub(m.last.touched) > reuseWindow {
		m.last = download{}
	}
	m.downloads.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, u := range m.pending {
		if now.Sub(u.touched) > idle {
			m.remove(id, u)
		}
	}
}

// Published must only run after Send succeeds (including an existing receipt).
// A failed send leaves the upload available for cancellation or retry.
func (m *Manager) Published(group, member string, ids []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		if u := m.pending[id]; u != nil && u.group == group && u.owner == member {
			m.remove(id, u)
		}
	}
}

func (m *Manager) start(ctx context.Context, group, member, name string, size int) (string, error) {
	label, err := displayName(name)
	if err != nil {
		return "", err
	}
	if size < 0 || size > maxMessage {
		return "", Error("单个附件大小不能超过 50 MiB。")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var mine, pending int
	var reservedBytes int64
	now := time.Now()
	for id, u := range m.pending {
		if now.Sub(u.touched) > idle {
			m.remove(id, u)
		} else if u.group == group {
			pending++
			reservedBytes += int64(u.size)
			if u.owner == member {
				mine++
			}
		}
	}
	if mine >= 12 || pending >= 96 || reservedBytes+int64(size) > 512<<20 || len(m.pending) >= maxStagedFiles || m.reserved+int64(size) > maxStagedBytes {
		return "", Error("正在上传的附件过多，请先完成或取消已有上传。")
	}
	count, total, err := m.db.Usage(ctx, group)
	if err != nil {
		return "", err
	}
	if count+int64(pending) >= store.MaxGroupFiles || total+reservedBytes+int64(size) > store.MaxGroupBytes {
		return "", Error("本群附件存储已满。")
	}
	var token [16]byte
	rand.Read(token[:])
	id := encoding.EncodeToString(token[:])
	m.pending[id] = &upload{group: group, owner: member, name: label, size: size, touched: now, parts: make([][]byte, (size+chunk-1)/chunk)}
	m.reserved += int64(size)
	return id, nil
}

func partSize(size, index int) (int, error) {
	if index < 0 || index >= max(1, (size+chunk-1)/chunk) {
		return 0, Error("附件分块编号无效。")
	}
	return min(chunk, size-index*chunk), nil
}

func (u *upload) put(index int, data string) error {
	n, err := partSize(u.size, index)
	if err != nil {
		return err
	}
	if len(data) != encoding.EncodedLen(n) {
		return Error("附件分块长度不符。")
	}
	raw, err := encoding.DecodeString(data)
	if err != nil || len(raw) != n {
		return Error("附件分块格式无效。")
	}
	if n > 0 {
		if prev := u.parts[index]; prev == nil {
			u.parts[index] = raw
		} else if !bytes.Equal(prev, raw) {
			return Error("已上传分块与重试内容不符。")
		}
	}
	u.touched = time.Now()
	return nil
}

func (m *Manager) Call(ctx context.Context, group, member, action string, raw json.RawMessage) (any, error) {
	var d struct {
		ID, Name    string
		Size, Index *int
		Data        *string
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if group == "" || member == "" || json.Unmarshal(raw, &d) != nil {
		return nil, store.ErrInvalid
	}
	if action == "fileStart" {
		if d.Size == nil {
			return nil, store.ErrInvalid
		}
		id, err := m.start(ctx, group, member, d.Name, *d.Size)
		if err != nil {
			return nil, err
		}
		return map[string]string{"id": id}, nil
	}
	if !fileID.MatchString(d.ID) {
		return nil, store.ErrInvalid
	}
	if action == "fileGet" {
		if d.Index == nil {
			return nil, store.ErrInvalid
		}
		part, err := m.downloadPart(ctx, group, d.ID, *d.Index)
		if err != nil {
			return nil, err
		}
		return map[string]string{"data": encoding.EncodeToString(part)}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.pending[d.ID]
	if u == nil || u.group != group || u.owner != member || time.Since(u.touched) > idle {
		return nil, store.ErrMissing
	}
	switch action {
	case "filePut":
		if d.Index == nil || d.Data == nil {
			return nil, store.ErrInvalid
		}
		if err := u.put(*d.Index, *d.Data); err != nil {
			return nil, err
		}
	case "fileDrop":
		m.remove(d.ID, u)
	default:
		return nil, store.ErrInvalid
	}
	return map[string]bool{"ok": true}, nil
}

func (m *Manager) Resolve(ctx context.Context, group, member string, ids []string) ([]store.Attachment, error) {
	if group == "" || member == "" {
		return nil, store.ErrInvalid
	}
	if len(ids) > 6 {
		return nil, Error("每条消息最多 6 个附件，不能重复。")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !fileID.MatchString(id) {
			return nil, store.ErrInvalid
		}
		if seen[id] {
			return nil, Error("每条消息最多 6 个附件，不能重复。")
		}
		seen[id] = true
	}
	// Snapshot all staged parts under one lock. Accepted chunks are immutable.
	// Check the combined reservation before allocating any assembled file.
	staged, remaining, err := m.snapshot(group, member, ids)
	if err != nil {
		return nil, err
	}
	result := make([]store.Attachment, len(ids))
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if u := staged[i]; u != nil {
			data := bytes.Join(u.parts, nil)
			result[i] = store.Attachment{ID: id, Name: u.name, Type: contentType(data), Data: data}
			continue
		}
		// A previous attempt may already have committed. Only its owner can retry.
		f, err := m.db.LoadAttachment(ctx, group, id, member)
		if err != nil {
			return nil, err
		}
		if len(f.Data) > remaining {
			return nil, Error("每条消息的附件合计不能超过 50 MiB。")
		}
		remaining -= len(f.Data)
		result[i] = f
	}
	return result, nil
}

func (m *Manager) snapshot(group, member string, ids []string) ([]*upload, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	staged := make([]*upload, len(ids))
	remaining := maxMessage
	for i, id := range ids {
		if u := m.pending[id]; u != nil {
			if u.group != group || u.owner != member || time.Since(u.touched) > idle {
				return nil, 0, store.ErrMissing
			}
			remaining -= u.size
			if remaining < 0 {
				return nil, 0, Error("每条消息的附件合计不能超过 50 MiB。")
			}
			staged[i] = u
		}
	}
	for _, u := range staged {
		if u == nil {
			continue
		}
		for _, part := range u.parts {
			if part == nil {
				return nil, 0, Error("请等待附件上传完成。")
			}
		}
	}
	return staged, remaining, nil
}
