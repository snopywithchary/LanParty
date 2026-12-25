package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tongpin.local/lan/internal/server/store"
)

type request = map[string]any

// Count full-object reads at the store boundary, independent of disk speed.
type countingArchive struct {
	archive
	data  []byte
	loads int
}

func (a *countingArchive) LoadAttachment(ctx context.Context, group, id, owner string) (store.Attachment, error) {
	if group != "g" || owner != "" {
		return store.Attachment{}, store.ErrMissing
	}
	a.loads++
	return store.Attachment{ID: id, Data: a.data}, nil
}

func TestDownloadReadCount(t *testing.T) {
	a := &countingArchive{data: make([]byte, maxMessage)}
	m := &Manager{db: a}
	id := strings.Repeat("x", 22)
	for i := range maxMessage / chunk {
		if _, err := call(t, m, "g", "owner", "fileGet", request{"id": id, "index": i}); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d chunks, %d store loads, %d MiB requested", maxMessage/chunk, a.loads, a.loads*maxMessage>>20)
	if a.loads != 1 {
		t.Fatal("expected a single full read per download")
	}
	if _, err := call(t, m, "h", "owner", "fileGet", request{"id": id, "index": 0}); !errors.Is(err, store.ErrMissing) {
		t.Fatal("cross-group read", err)
	}
	if _, err := m.Resolve(t.Context(), "g", "peer", []string{id}); !errors.Is(err, store.ErrMissing) {
		t.Fatal("download used for owner replay", err)
	}
	m.Expire(time.Now().Add(2 * time.Minute))
	if _, err := call(t, m, "g", "owner", "fileGet", request{"id": id, "index": 0}); err != nil || a.loads != 2 {
		t.Fatal("stale download", err)
	}
}

func TestConcurrentDownloadsShareOneObject(t *testing.T) {
	a := &countingArchive{data: make([]byte, chunk+1)}
	m := &Manager{db: a}
	id := strings.Repeat("A", 22)
	next := strings.Repeat("B", 22)
	const readers = 12
	done := make(chan error, readers)
	for range readers {
		go func() {
			_, err := m.downloadPart(t.Context(), "g", id, 1)
			done <- err
		}()
	}
	for range readers {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if a.loads != 1 {
		t.Fatalf("concurrent loads %d", a.loads)
	}
	for _, file := range []string{next, id} {
		if _, err := m.downloadPart(t.Context(), "g", file, 1); err != nil {
			t.Fatal(err)
		}
	}
	if a.loads != 3 {
		t.Fatalf("expected eviction on file change, got %d full loads", a.loads)
	}
}

func fixture(t *testing.T) *Manager {
	t.Helper()
	db, err := store.Open(t.TempDir(), bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return New(db)
}

func call(t *testing.T, m *Manager, group, member, op string, v request) (any, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return m.Call(t.Context(), group, member, op, raw)
}

func start(t *testing.T, m *Manager, group, member, name string, size int) string {
	t.Helper()
	p, err := call(t, m, group, member, "fileStart", request{"name": name, "size": size, "type": "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	id := p.(map[string]string)["id"]
	if !fileID.MatchString(id) {
		t.Fatal("bad id")
	}
	return id
}

func TestStagingAndPublishedRetry(t *testing.T) {
	m := fixture(t)
	ctx := t.Context()
	const group = "1234567890"
	first := bytes.Repeat([]byte{73}, chunk)
	last := []byte("独立的测试内容")
	id := start(t, m, group, "a", "C:\\临时\\..\\报告.txt", chunk+len(last))
	ids := []string{id}
	put := func(owner string, index int, part []byte) error {
		_, err := call(t, m, group, owner, "filePut", request{"id": id, "index": index, "data": encoding.EncodeToString(part)})
		return err
	}
	if put("b", 1, last) == nil || put("a", -1, last) == nil || put("a", 2, last) == nil || put("a", 0, first[1:]) == nil {
		t.Fatal("accepted invalid part or owner")
	}
	if err := put("a", 1, last); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resolve(ctx, group, "a", ids); err == nil {
		t.Fatal("incomplete upload")
	}
	if put("a", 0, first) != nil || put("a", 0, first) != nil || put("a", 0, bytes.Repeat([]byte{1}, chunk)) == nil {
		t.Fatal("part retry")
	}
	if _, err := m.Resolve(ctx, group, "b", ids); err == nil {
		t.Fatal("cross-owner")
	}
	if _, err := m.Resolve(ctx, "9999999999", "a", ids); err == nil {
		t.Fatal("cross-group")
	}
	get := func(group string, index int) (any, error) {
		return call(t, m, group, "b", "fileGet", request{"id": id, "index": index})
	}
	if _, err := get(group, 0); err == nil {
		t.Fatal("unpublished content")
	}
	files, err := m.Resolve(ctx, group, "a", ids)
	if err != nil || len(files) != 1 || files[0].Name != "报告.txt" || files[0].Type != "application/octet-stream" || !bytes.Equal(files[0].Data, append(first, last...)) {
		t.Fatal("invalid staged file", err)
	}
	in := store.Input{Sender: store.Sender{GroupID: group, MemberID: "a", Role: "human"}, From: "小甲", RequestID: "send-with-files-123456", Files: files}
	db := m.db.(*store.Store)
	original, err := db.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	m.Published(group, "a", ids)
	if m.reserved != 0 || len(m.pending) != 0 {
		t.Fatal("staging not released")
	}
	if put("a", 0, first) == nil {
		t.Fatal("changed published data")
	}
	if _, err := m.Resolve(ctx, group, "b", ids); err == nil {
		t.Fatal("peer claimed committed data")
	}
	in.Files, err = m.Resolve(ctx, group, "a", ids)
	if err != nil {
		t.Fatal(err)
	}
	again, err := db.Send(ctx, in)
	if err != nil || again.ID != original.ID {
		t.Fatal("lost receipt", err)
	}
	for i, want := range [][]byte{first, last} {
		p, err := get(group, i)
		if err != nil || p.(map[string]string)["data"] != encoding.EncodeToString(want) {
			t.Fatal("download", i, err)
		}
	}
	if _, err := get(group, 2); err == nil {
		t.Fatal("extra part")
	}
	if _, err := get("9999999999", 0); err == nil {
		t.Fatal("wrong group")
	}
}

func TestNamesImagesAndZeroBytes(t *testing.T) {
	m := fixture(t)
	inputs := []string{"\x89PNG\r\n\x1a\n", "\xff\xd8\xff", "GIF89a", "RIFF....WEBP", "<svg/>", ""}
	want := []string{"image/png", "image/jpeg", "image/gif", "image/webp", "application/octet-stream", "application/octet-stream"}
	var ids []string
	for _, data := range inputs {
		id := start(t, m, "g", "a", "../CON.png. ", len(data))
		_, err := call(t, m, "g", "a", "filePut", request{"id": id, "index": 0, "data": encoding.EncodeToString([]byte(data))})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	files, err := m.Resolve(t.Context(), "g", "a", ids)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		if f.ID != ids[i] || f.Type != want[i] || f.Name != "_CON.png" {
			t.Fatal(i, f)
		}
	}
	for _, bad := range [][]string{append(ids, ids[0]), {ids[0], ids[0]}} {
		if _, err := m.Resolve(t.Context(), "g", "a", bad); err == nil {
			t.Fatal("invalid list accepted")
		}
	}
	if name, _ := displayName("e\u0301?\u202E.txt"); name != "é__.txt" {
		t.Fatal(name)
	}
	for _, name := range []string{"../..", "\\", " ", strings.Repeat("字", 74)} {
		var msg Error
		if _, err := displayName(name); !errors.As(err, &msg) {
			t.Fatal("name accepted", name)
		}
	}
}

func TestLimitsCancelAndExpiry(t *testing.T) {
	m := fixture(t)
	ctx := t.Context()
	for _, size := range []any{nil, -1, 1.5, maxMessage + 1} {
		if _, err := call(t, m, "g", "a", "fileStart", request{"name": "test", "size": size}); err == nil {
			t.Fatal("bad size", size)
		}
	}
	var ids []string
	for range 10 {
		ids = append(ids, start(t, m, "g", "a", "test", maxMessage))
	}
	if _, err := call(t, m, "g", "b", "fileStart", request{"name": "test", "size": 13 << 20}); err == nil {
		t.Fatal("group limit")
	}
	for range 2 {
		start(t, m, "g", "a", "empty", 0)
	}
	if _, err := call(t, m, "g", "a", "fileStart", request{"name": "test", "size": 0}); err == nil {
		t.Fatal("member limit")
	}
	if _, err := call(t, m, "g", "b", "fileDrop", request{"id": ids[0]}); err == nil {
		t.Fatal("peer cancelled upload")
	}
	if _, err := call(t, m, "g", "a", "fileDrop", request{"id": ids[0]}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resolve(ctx, "g", "a", ids[:1]); err == nil {
		t.Fatal("cancelled file")
	}
	z := start(t, m, "h", "a", "empty", 0)
	if _, err := m.Resolve(ctx, "h", "a", []string{z}); err != nil {
		t.Fatal("zero byte file", err)
	}
	m.Expire(time.Now().Add(idle + time.Minute))
	if len(m.pending) != 0 || m.reserved != 0 {
		t.Fatal("quota not reclaimed")
	}
	if _, err := m.Resolve(ctx, "h", "a", []string{z}); err == nil {
		t.Fatal("expired item")
	}
}

func TestTotalReservationAndMalformedParts(t *testing.T) {
	m := fixture(t)
	full := start(t, m, "g", "a", "full", maxMessage)
	small := start(t, m, "g", "a", "small", 1)
	if _, err := m.Resolve(t.Context(), "g", "a", []string{full, small}); err == nil || !strings.Contains(err.Error(), "合计") {
		t.Fatal("checked incomplete parts before total reservation", err)
	}
	for _, bad := range []request{
		{"id": small, "index": 0, "data": "AA=="},
		{"id": small, "index": 0, "data": "AB"},
		{"id": small, "index": 0, "data": "! "},
		{"id": small, "data": "AA"},
		{"id": small, "index": 0},
		{"id": small, "index": 0.5, "data": "AA"},
	} {
		if _, err := call(t, m, "g", "a", "filePut", bad); err == nil {
			t.Fatal("bad part accepted")
		}
	}
	if _, err := call(t, m, "g", "a", "filePut", request{"id": small, "index": 0, "data": "AA"}); err != nil {
		t.Fatal(err)
	}
	m.Published("g", "b", []string{small})
	files, err := m.Resolve(t.Context(), "g", "a", []string{small})
	if err != nil || len(files) != 1 || !bytes.Equal(files[0].Data, []byte{0}) {
		t.Fatal("invalid upload", err)
	}
}
