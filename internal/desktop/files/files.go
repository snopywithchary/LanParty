// Package files keeps local paths on the native side of the desktop bridge.
package files

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

const (
	chunk    = 256 << 10
	maxBytes = 50 << 20
	maxFiles = 6
)

type Dialogs struct {
	Pick func(images bool) ([]string, error)
	Save func(name string) (string, error)
}

type Metadata struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Type  string `json:"type"`
	Token string `json:"token"`
}

type Service struct {
	dialogs  Dialogs
	dialog   sync.Mutex
	mu       sync.Mutex
	selected map[string][]byte
}

func New(dialogs Dialogs) *Service {
	return &Service{dialogs: dialogs, selected: make(map[string][]byte)}
}

var (
	errDialog   = errors.New("无法打开文件对话框。")
	errRead     = errors.New("无法读取所选文件，请重新选择。")
	errSave     = errors.New("无法保存附件，请检查保存位置和可用空间。")
	errSize     = errors.New("附件合计最多 50 MB。")
	errPart     = errors.New("附件分块无效，请重新下载。")
	fileID      = regexp.MustCompile(`^[a-zA-Z0-9_-]{22}$`)
	invalidName = regexp.MustCompile(`[\x00-\x1f\x7f<>:"/\\|?*\x{202a}-\x{202e}\x{2066}-\x{2069}]`)
	encoding    = base64.RawURLEncoding.Strict()
)

// Snapshot only the selected bytes, so a later rename/replacement cannot
// redirect an existing token. No file handles or paths remain after Pick.
func snapshot(path string, remaining int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errRead
	}
	if info.Size() > remaining {
		return nil, errSize
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errRead
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) || current.Size() != info.Size() {
		return nil, errRead
	}
	data := make([]byte, info.Size())
	if _, err = io.ReadFull(f, data); err != nil {
		return nil, errRead
	}
	return data, nil
}

func (s *Service) Pick(images bool) ([]Metadata, error) {
	if s.dialogs.Pick == nil || !s.dialog.TryLock() {
		return nil, errDialog
	}
	defer s.dialog.Unlock()
	paths, err := s.dialogs.Pick(images)
	if err != nil {
		return nil, errDialog
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(paths)+len(s.selected) > maxFiles {
		return nil, errors.New("一条消息最多 6 个附件。")
	}
	remaining := int64(maxBytes)
	for _, data := range s.selected {
		remaining -= int64(len(data))
	}
	additions := make(map[string][]byte)
	items := make([]Metadata, 0, len(paths))
	for _, path := range paths {
		data, err := snapshot(path, remaining)
		if err != nil {
			return nil, err
		}
		kind := http.DetectContentType(data)
		switch kind {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			if images {
				return nil, errors.New("请选择 PNG、JPEG、GIF 或 WebP 图片。")
			}
			kind = "application/octet-stream"
		}
		token := rand.Text()
		additions[token] = data
		remaining -= int64(len(data))
		items = append(items, Metadata{Name: filepath.Base(path), Size: int64(len(data)), Type: kind, Token: token})
	}
	maps.Copy(s.selected, additions)
	return items, nil
}

func (s *Service) Read(token string, index int) (string, error) {
	s.mu.Lock()
	data, ok := s.selected[token]
	s.mu.Unlock()
	if !ok || index < 0 || index >= max(1, (len(data)+chunk-1)/chunk) {
		return "", errRead
	}
	start := index * chunk
	return encoding.EncodeToString(data[start:min(start+chunk, len(data))]), nil
}

func (s *Service) Drop(token string) {
	s.mu.Lock()
	delete(s.selected, token)
	s.mu.Unlock()
}

func (s *Service) Download(ctx context.Context, name, id string, size int64, call func(context.Context, string, json.RawMessage) (json.RawMessage, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if size < 0 || size > maxBytes || !fileID.MatchString(id) || len(name) > 220 || !filepath.IsLocal(name) || invalidName.MatchString(name) || strings.TrimRight(name, ". ") != name || call == nil {
		return errors.New("附件信息无效。")
	}
	if s.dialogs.Save == nil || !s.dialog.TryLock() {
		return errDialog
	}
	dest, err := s.dialogs.Save(name)
	s.dialog.Unlock()
	if err != nil {
		return errDialog
	}
	if dest == "" {
		return nil
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// A failed or cancelled transfer must leave an existing destination intact.
	f, err := os.CreateTemp(filepath.Dir(dest), ".tongpin-download-*")
	if err != nil {
		return errSave
	}
	saved := false
	defer func() {
		if !saved {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	for i := 0; i < max(1, (int(size)+chunk-1)/chunk); i++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		request, _ := json.Marshal(map[string]any{"id": id, "index": i})
		raw, err := call(ctx, "fileGet", request)
		if err != nil {
			return err
		}
		var part struct {
			Data *string `json:"data"`
		}
		expected := min(chunk, int(size)-i*chunk)
		if json.Unmarshal(raw, &part) != nil || part.Data == nil || len(*part.Data) != encoding.EncodedLen(expected) {
			return errPart
		}
		data, err := encoding.DecodeString(*part.Data)
		if err != nil || len(data) != expected {
			return errPart
		}
		if _, err = f.Write(data); err != nil {
			return errSave
		}
	}
	if err = f.Close(); err != nil {
		return errSave
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if os.Rename(f.Name(), dest) != nil {
		return errSave
	}
	saved = true
	return nil
}
