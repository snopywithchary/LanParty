package files

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleID = "0123456789abcdefghijkl"

func TestSelectionTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "接口文档.txt")
	original := append(bytes.Repeat([]byte{0xff}, chunk), []byte("末尾")...)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	service := New(Dialogs{Pick: func(images bool) ([]string, error) { return []string{path}, nil }})
	picked, err := service.Pick(false)
	if err != nil || len(picked) != 1 {
		t.Fatal("selection failed", err)
	}
	item := picked[0]
	if item.Name != "接口文档.txt" || item.Size != int64(len(original)) || item.Type != "application/octet-stream" || item.Token == "" {
		t.Fatal("unexpected metadata")
	}
	raw, err := json.Marshal(item)
	var keys map[string]any
	if err != nil || json.Unmarshal(raw, &keys) != nil || len(keys) != 4 || keys["name"] != item.Name || keys["token"] != item.Token || keys["size"] != float64(item.Size) || keys["type"] != item.Type {
		t.Fatal("unexpected bridge fields")
	}
	if err := os.WriteFile(path, []byte("替换内容"), 0600); err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]byte{original[:chunk], original[chunk:]} {
		data, err := service.Read(item.Token, i)
		if err != nil || data != base64.RawURLEncoding.EncodeToString(want) {
			t.Fatalf("snapshot chunk %d changed", i)
		}
	}
	for _, index := range []int{-1, 2, 1 << 30} {
		if _, err := service.Read(item.Token, index); err == nil {
			t.Fatal("accepted invalid index")
		}
	}
	if _, err := service.Read(path, 0); err == nil || strings.Contains(err.Error(), path) {
		t.Fatal("path accepted or exposed")
	}
	service.Drop(item.Token)
	if _, err := service.Read(item.Token, 0); err == nil {
		t.Fatal("revoked token remains usable")
	}
}

func TestSelectionLimits(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "图.png")
	if err := os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "假图片.png")
	if err := os.WriteFile(fake, []byte("not a PNG"), 0600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "超出上限")
	if err := os.WriteFile(large, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, maxBytes+1); err != nil {
		t.Fatal(err)
	}
	var paths []string
	service := New(Dialogs{Pick: func(images bool) ([]string, error) { return paths, nil }})
	if items, err := service.Pick(true); err != nil || items == nil || len(items) != 0 {
		t.Fatal("cancel should return an empty list")
	}
	for _, paths = range [][]string{{image, fake}, {image, dir}, {image, large}, {image, image, image, image, image, image, image}} {
		if items, err := service.Pick(true); err == nil || len(items) != 0 || strings.Contains(err.Error(), dir) {
			t.Fatal("invalid selection accepted or path exposed")
		}
	}
	paths = []string{image, image, image, image, image, image}
	items, err := service.Pick(true)
	if err != nil || len(items) != 6 || items[0].Type != "image/png" {
		t.Fatal("failed selections leaked quota", err)
	}
	paths = []string{image}
	if _, err = service.Pick(true); err == nil {
		t.Fatal("outstanding selection exceeds six files")
	}
	for _, item := range items {
		service.Drop(item.Token)
	}
	if err = os.Truncate(large, maxBytes); err != nil {
		t.Fatal(err)
	}
	paths = []string{image, large}
	if _, err = service.Pick(false); !errors.Is(err, errSize) {
		t.Fatal("combined size ignored", err)
	}
}

func TestDownloadChunks(t *testing.T) {
	for _, body := range [][]byte{nil, append(bytes.Repeat([]byte{0xfb}, chunk), []byte("第二块")...)} {
		dest := filepath.Join(t.TempDir(), "另存为.md")
		if err := os.WriteFile(dest, []byte("旧数据"), 0600); err != nil {
			t.Fatal(err)
		}
		service := New(Dialogs{Save: func(name string) (string, error) {
			if name != "接口.md" {
				t.Fatal("unexpected suggested name")
			}
			return dest, nil
		}})
		index := 0
		err := service.Download(t.Context(), "接口.md", sampleID, int64(len(body)), func(ctx context.Context, action string, raw json.RawMessage) (json.RawMessage, error) {
			var request struct {
				ID    string
				Index *int
			}
			if action != "fileGet" || json.Unmarshal(raw, &request) != nil || request.ID != sampleID || request.Index == nil || *request.Index != index {
				t.Fatal("unexpected fileGet request")
			}
			part := body[index*chunk : min(len(body), (index+1)*chunk)]
			index++
			return json.Marshal(map[string]string{"data": base64.RawURLEncoding.EncodeToString(part)})
		})
		if err != nil || index != max(1, (len(body)+chunk-1)/chunk) {
			t.Fatal("download failed", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(got, body) {
			t.Fatal("saved bytes changed", err)
		}
	}
}

func TestDownloadFailurePreservesTarget(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "现有文件")
	if err := os.WriteFile(dest, []byte("保留"), 0600); err != nil {
		t.Fatal(err)
	}
	service := New(Dialogs{Save: func(name string) (string, error) { return dest, nil }})
	for _, mode := range []string{"cancel", "network", "missing", "short", "encoding"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			err := service.Download(ctx, "接口.md", sampleID, chunk+1, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
				calls++
				if calls == 1 {
					return json.Marshal(map[string]string{"data": encoding.EncodeToString(make([]byte, chunk))})
				}
				switch mode {
				case "cancel":
					cancel()
					return json.RawMessage(`{"data":"AA"}`), nil
				case "network":
					return nil, errors.New("offline")
				case "missing":
					return json.RawMessage(`{}`), nil
				case "short":
					return json.RawMessage(`{"data":""}`), nil
				default:
					return json.RawMessage(`{"data":"AB"}`), nil
				}
			})
			if err == nil || calls != 2 {
				t.Fatal("bad transfer accepted", err)
			}
			got, err := os.ReadFile(dest)
			if err != nil || string(got) != "保留" {
				t.Fatal("target changed", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatal("partial download left behind", err)
			}
		})
	}
}

func TestDownloadRestrictedToDialog(t *testing.T) {
	prompts := 0
	service := New(Dialogs{Save: func(name string) (string, error) { prompts++; return "", nil }})
	call := func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("unexpected file access")
		return nil, nil
	}
	for _, name := range []string{"", ".", "..", "../a", `..\a`, `C:\a`, "file:stream", "a\x00.txt", "反转\u202Etxt.exe"} {
		if err := service.Download(t.Context(), name, sampleID, 1, call); err == nil {
			t.Fatal("invalid name accepted")
		}
	}
	for _, size := range []int64{-1, maxBytes + 1} {
		if err := service.Download(t.Context(), "文档", sampleID, size, call); err == nil {
			t.Fatal("invalid size accepted")
		}
	}
	if err := service.Download(t.Context(), "文档", "invalid", 1, call); err == nil || prompts != 0 {
		t.Fatal("invalid request reached dialog")
	}
	if err := service.Download(t.Context(), "文档", sampleID, 1, call); err != nil || prompts != 1 {
		t.Fatal("cancelled dialog made a request")
	}
}
