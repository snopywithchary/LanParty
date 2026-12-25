package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sync"
)

// Web keeps the previous snapshot available for an in-flight page load.
// The embedded UI remains the default for single-file deployments.
type Web struct {
	fs.FS
	root              *os.Root
	mu                sync.Mutex
	current, previous webSnapshot
}
type webSnapshot struct {
	id    string
	files map[string][]byte
}

func OpenWeb(dir string) (*Web, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	web := &Web{root: root, FS: root.FS()}
	if err = web.refresh(); err != nil {
		root.Close()
		return nil, err
	}
	return web, nil
}
func (w *Web) Close() error { return w.root.Close() }

var badWeb = errors.New("网页资源缺失、损坏或版本不兼容，请检查 release.json 和配套文件")

func (w *Web) read(name string, limit int64) ([]byte, error) {
	f, err := w.root.Open(name)
	if err != nil {
		return nil, badWeb
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, badWeb
	}
	return io.ReadAll(io.LimitReader(f, limit))
}
func (w *Web) refresh() error {
	raw, err := w.read("release.json", 16384)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("%x", sha256.Sum256(raw))
	if id == w.current.id {
		return nil
	}
	var release struct {
		API   int
		Files map[string]string
	}
	if json.Unmarshal(raw, &release) != nil || release.API != 2 || len(release.Files) != len(types) {
		return badWeb
	}
	next := webSnapshot{id, make(map[string][]byte)}
	for file := range types {
		content, err := w.read(file, 32<<20)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(content)) != release.Files[file] {
			return badWeb
		}
		if file == "index.html" || file == "diagram.html" || file == "client.js" {
			for name := range types {
				content = bytes.ReplaceAll(content, []byte("/"+name), []byte("/ui/"+id+"/"+name))
			}
		}
		next.files[file] = content
	}
	w.previous, w.current = w.current, next
	return nil
}
func (w *Web) asset(file, id string) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if file == "index.html" && id == "" {
		if err := w.refresh(); err != nil {
			return nil, err
		}
	}
	if id == "" || id == w.current.id {
		return w.current.files[file], nil
	}
	if id == w.previous.id {
		return w.previous.files[file], nil
	}
	return nil, badWeb
}
