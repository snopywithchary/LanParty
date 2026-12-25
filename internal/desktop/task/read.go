package task

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"tongpin.local/lan/internal/desktop/wake"
)

type downloaded struct {
	file wake.File
	data []byte
	path string
}

func (t *Task) load(ctx context.Context, id string) (*downloaded, error) {
	if saved := t.loaded[id]; saved != nil {
		return saved, nil
	}
	t.mu.Lock()
	f, ok := t.allowed[id]
	t.mu.Unlock()
	remaining := int64(maxBytes)
	for _, in := range t.loaded {
		remaining -= in.file.Size
	}
	if !ok || !fileID.MatchString(id) || len(t.loaded) >= maxFiles || f.Size < 0 || f.Size > remaining {
		return nil, errFile
	}
	data, err := t.download(ctx, f)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if f.Digest != "" {
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.Digest {
			return nil, errFile
		}
		f.Digest = "" // Integrity metadata stays on the desktop.
	}
	item := &downloaded{file: f, data: data}
	t.loaded[id] = item
	return item, nil
}

func (t *Task) readFile(ctx context.Context, id string, offset int, save bool) (ToolResult, error) {
	item, err := t.load(ctx, id)
	if err != nil {
		return ToolResult{}, err
	}
	f := item.file
	if save {
		if err = t.ensureDir(); err != nil {
			return ToolResult{}, err
		}
		if item.path == "" {
			ext := fold(strings.TrimPrefix(filepath.Ext(f.Name), "."))
			if !slices.Contains(docs, ext) {
				ext = "bin"
			}
			if image := images[f.Type]; image != "" {
				ext = image
			}
			// The cache index is unique even when reads and downloads interleave.
			name := fmt.Sprintf("input-%d.%s", len(t.owned), ext)
			if err = t.write(name, item.data); err != nil {
				return ToolResult{}, err
			}
			item.path = name
		}
		info, err := t.root.Lstat(item.path)
		if err != nil || !same(t.owned[item.path], info) {
			return ToolResult{}, errFile
		}
		return result(map[string]any{"file": f, "path": filepath.Base(t.Dir) + "/" + item.path})
	}
	if _, ok := images[f.Type]; ok {
		if offset != 0 || http.DetectContentType(item.data) != f.Type {
			return ToolResult{}, errFile
		}
		return ToolResult{ImageURL: "data:" + f.Type + ";base64," + base64.StdEncoding.EncodeToString(item.data)}, nil
	}
	if bytes.HasPrefix(item.data, []byte("%PDF-")) || bytes.IndexByte(item.data, 0) >= 0 || !utf8.Valid(item.data) {
		return ToolResult{Text: "该附件需要本机处理，请使用 download_attachment。"}, nil
	}
	// Offsets count Unicode code points, not bytes. Never cut a UTF-8 sequence.
	data := item.data
	for n := 0; n < offset; n++ {
		if len(data) == 0 {
			return ToolResult{}, errFile
		}
		_, size := utf8.DecodeRune(data)
		data = data[size:]
	}
	const page = 4096
	end := 0
	for n := 0; end < len(data) && n < page; n++ {
		_, size := utf8.DecodeRune(data[end:])
		end += size
	}
	out := map[string]any{"file": f, "text": string(data[:end])}
	if end < len(data) {
		out["nextOffset"] = offset + page
	}
	return result(out)
}
