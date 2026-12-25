package task

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"tongpin.local/lan/internal/desktop/wake"
)

// Only used to decide whether the existing grouping limits require splitting.
func candidates(m wake.Message, h history) []wake.File {
	var inputs []wake.File
	ids := map[string]bool{}
	names := map[string]bool{}
	take := func(msg wake.Message, source string) {
		for _, f := range msg.Files {
			name := displayName(f.Name)
			if name == "" || f.ID == "" || ids[f.ID] || source == "recent" && names[fold(name)] {
				continue
			}
			ids[f.ID] = true
			names[fold(name)] = true
			inputs = append(inputs, f)
		}
	}
	take(m, "current")
	if h.Quote != nil {
		take(*h.Quote, "quote")
	}
	for _, match := range h.Matches {
		if match.Cursor != "" && number(match.Cursor) >= number(m.Cursor) {
			continue
		}
		take(match, "recent")
	}
	return inputs
}

var images = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif", "image/webp": "webp"}
var docs = strings.Fields("md markdown mdx txt log csv tsv json jsonl xml toml yaml yml ini rst tex pdf doc docx xls xlsx ppt pptx odt ods odp rtf htm html zip rar 7z tar tgz gz bz2 xz")

func (t *Task) download(ctx context.Context, f wake.File) ([]byte, error) {
	data := make([]byte, 0, int(f.Size))
	for i := 0; i < max(1, (int(f.Size)+chunk-1)/chunk); i++ {
		var part struct{ Data *string }
		if err := invoke(ctx, t.call, "fileGet", map[string]any{"id": f.ID, "index": i}, &part); err != nil {
			return nil, err
		}
		n := min(chunk, int(f.Size)-len(data))
		if part.Data == nil || len(*part.Data) != encoding.EncodedLen(n) {
			return nil, errFile
		}
		raw, err := encoding.DecodeString(*part.Data)
		if err != nil || len(raw) != n {
			return nil, errFile
		}
		data = append(data, raw...)
	}
	return data, nil
}

// The caller has already checked the bound, file identity and link count.
// Recheck the same open handle after reading to catch concurrent changes.
func readSnapshot(f *os.File, info os.FileInfo) ([]byte, error) {
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, errFile
	}
	after, err := f.Stat()
	if err != nil || !same(info, after) || !singleLink(f) {
		return nil, errFile
	}
	return data, nil
}

func (t *Task) snapshot(name string, remaining int64) ([]byte, error) {
	if !t.valid() {
		return nil, errDirectory
	}
	info, err := t.root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errFile
	}
	for known, owned := range t.owned {
		if name != known && os.SameFile(info, owned) {
			return nil, errFile
		}
	}
	f, err := t.root.Open(name)
	if err != nil {
		return nil, errFile
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !same(info, before) || !singleLink(f) {
		return nil, errFile
	}
	t.owned[name] = info
	if info.Size() > remaining {
		return nil, errors.New("回复附件合计不能超过 50 MiB。")
	}
	data, err := readSnapshot(f, info)
	if err != nil {
		return nil, err
	}
	current, err := t.root.Lstat(name)
	if err != nil || !same(info, current) || !t.valid() {
		return nil, errFile
	}
	if sensitive.Match(data) {
		return nil, errAnswer
	}
	return data, nil
}

// Snapshot only exact, single-component names in the current task directory.
func (t *Task) output(name string, remaining int64) ([]byte, error) {
	if !t.valid() {
		return nil, errDirectory
	}
	list, err := os.ReadDir(t.Dir)
	if err != nil || !slices.ContainsFunc(list, func(e os.DirEntry) bool { return e.Name() == name }) {
		return nil, errFile
	}
	return t.snapshot(name, remaining)
}

// The CLI and the automatic reply path share the same all-or-nothing upload.
// Only validated snapshots cross this boundary, never the caller's paths.
type Attachment struct {
	Name string
	Data []byte
}

func upload(ctx context.Context, call Call, files []Attachment) ([]string, error) {
	var ids []string
	complete := false
	defer func() {
		if !complete {
			Drop(context.WithoutCancel(ctx), call, ids)
		}
	}()
	for _, document := range files {
		raw := document.Data
		var file struct{ ID string }
		if err := invoke(ctx, call, "fileStart", map[string]any{"name": document.Name, "size": len(raw)}, &file); err != nil {
			return nil, err
		}
		if !fileID.MatchString(file.ID) || slices.Contains(ids, file.ID) {
			return nil, errors.New("附件上传编号无效。")
		}
		ids = append(ids, file.ID)
		for offset := 0; offset < len(raw); offset += chunk {
			block := raw[offset:min(offset+chunk, len(raw))]
			if err := invoke(ctx, call, "filePut", map[string]any{"id": file.ID, "index": offset / chunk, "data": encoding.EncodeToString(block)}, nil); err != nil {
				return nil, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	complete = true
	return ids, nil
}

func Drop(ctx context.Context, call Call, ids []string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, id := range ids {
		_ = invoke(ctx, call, "fileDrop", map[string]any{"id": id}, nil)
	}
}
