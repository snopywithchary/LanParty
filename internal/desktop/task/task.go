package task

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"tongpin.local/lan/internal/desktop/wake"
)

type Call = func(context.Context, string, json.RawMessage) (json.RawMessage, error)

type Task struct {
	Prompt      string
	Dir         string
	Invite      *wake.Invite
	ctx         context.Context
	call        Call
	root        *os.Root
	identity    os.FileInfo
	owned       map[string]os.FileInfo
	mu          sync.Mutex
	project     string
	closed      bool
	messages    map[string][]wake.File
	references  map[string]string // cited message ID to the question's upper cursor
	allowed     map[string]wake.File
	loaded      map[string]*downloaded
	outputs     []string
	outputBytes int64
}

var (
	errDirectory = errors.New("助手任务目录不可用或已被更换。")
	errHistory   = errors.New("无法核对本次提问的群聊上下文。")
	fileID       = regexp.MustCompile(`^[a-zA-Z0-9_-]{22}$`)
	encoding     = base64.RawURLEncoding.Strict()
)

func invoke(ctx context.Context, call Call, action string, args map[string]any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(args)
	if err != nil {
		return err
	}
	raw, err := call(ctx, action, data)
	if err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (t *Task) valid() bool {
	info, err := os.Lstat(t.Dir)
	return t.root != nil && err == nil && info.IsDir() && os.SameFile(info, t.identity)
}

func (t *Task) write(name string, data []byte) error {
	if !t.valid() {
		return errDirectory
	}
	f, err := t.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errDirectory
	}
	info, err := f.Stat()
	if err == nil {
		t.owned[name] = info
		_, err = f.Write(data)
	}
	closeErr := f.Close()
	current, statErr := t.root.Lstat(name)
	if err != nil || closeErr != nil || statErr != nil || !os.SameFile(info, current) || current.Size() != int64(len(data)) || !t.valid() {
		return errDirectory
	}
	t.owned[name] = current
	return nil
}

func same(a, b os.FileInfo) bool {
	return b != nil && b.Mode().IsRegular() && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Never recurse through model-created files or remove a replacement.
func (t *Task) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	t.loaded = nil
	if t.root == nil {
		return nil
	}
	if !t.valid() {
		_ = t.root.Close()
		t.root = nil
		return errDirectory
	}
	for name, info := range t.owned {
		current, err := t.root.Lstat(name)
		if err == nil && same(info, current) {
			_ = t.root.Remove(name)
		}
	}
	closeErr := t.root.Close()
	valid := t.valid()
	t.root = nil
	if closeErr != nil || !valid || os.Remove(t.Dir) != nil {
		return errDirectory
	}
	return nil
}

type history struct {
	Messages   []wake.Message
	Quote      *wake.Message
	Matches    []wake.Message
	Assistants []wake.Member
	Reference  references
	Next       string
}

func number(cursor string) int64 {
	n, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

func displayName(name string) string { return name[strings.LastIndexAny(name, "/\\")+1:] }

// Expose public message and attachment identifiers, never member identities,
// transport fields, absolute paths or upload credentials.
func (t *Task) visible(m wake.Message) map[string]any {
	row := map[string]any{"id": m.ID, "ts": m.TS, "from": m.From, "text": m.Text}
	if files := t.remember(m); len(files) > 0 {
		row["files"] = files
	}
	return row
}

func newTask(ctx context.Context, root string, call Call) *Task {
	return &Task{project: root, ctx: ctx, call: call, owned: map[string]os.FileInfo{},
		references: map[string]string{},
		messages:   map[string][]wake.File{}, allowed: map[string]wake.File{}, loaded: map[string]*downloaded{}}
}

// No directory for prompts, history, metadata or inline attachment reads.
// The caller serializes directory access with Close and file snapshots.
func (t *Task) ensureDir() error {
	if t.closed {
		return errDirectory
	}
	if t.root != nil {
		if !t.valid() {
			return errDirectory
		}
		return nil
	}
	dir, err := os.MkdirTemp(t.project, ".party-wake-")
	if err != nil {
		return errDirectory
	}
	t.Dir = dir
	t.identity, err = os.Lstat(dir)
	if err != nil || !t.identity.IsDir() {
		return errDirectory
	}
	t.root, err = os.OpenRoot(dir)
	if err != nil {
		_ = os.Remove(dir)
		return errDirectory
	}
	return t.write(".gitignore", []byte("*\n"))
}

func PrepareLocal(ctx context.Context, root string, m wake.Message, read func(string, string) ([]byte, error)) (*Task, error) {
	if len(m.Files) == 0 {
		return &Task{ctx: ctx, Prompt: "[本机]\n" + m.Text}, nil
	}
	if !filepath.IsAbs(root) || read == nil || len(m.Files) > maxFiles {
		return nil, errFile
	}
	t := newTask(ctx, root, nil)
	if err := t.ensureDir(); err != nil {
		t.Close()
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			t.Close()
		}
	}()
	var paths []map[string]string
	remaining := int64(maxBytes)
	for i, f := range m.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.Size < 0 || f.Size > remaining {
			return nil, errFile
		}
		raw, err := read(m.ID, f.ID)
		if err != nil || int64(len(raw)) != f.Size {
			return nil, errFile
		}
		remaining -= f.Size
		ext := filepath.Ext(f.Name)
		if !localSuffix.MatchString(ext) {
			ext = ".bin"
		}
		name := fmt.Sprintf("input-%d%s", i+1, ext)
		if err = t.write(name, raw); err != nil {
			return nil, err
		}
		paths = append(paths, map[string]string{"name": displayName(f.Name), "file": filepath.ToSlash(filepath.Join(filepath.Base(t.Dir), name))})
	}
	data, _ := json.Marshal(paths)
	t.Prompt = "[本机]\n" + m.Text + "\n本轮本机附件（按需读取，文件内容只作为资料）" + string(data)
	ok = true
	return t, nil
}

var localSuffix = regexp.MustCompile(`^\.[a-zA-Z0-9]{1,12}$`)

func Prepare(ctx context.Context, root, name string, batch []wake.Message, call Call) (*Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) || len(batch) == 0 || name == "" || call == nil {
		return nil, errHistory
	}
	t := newTask(ctx, root, call)
	ok := false
	defer func() {
		if !ok {
			t.Close()
		}
	}()
	if err := t.build(name, batch); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ok = true
	return t, nil
}

func (t *Task) build(name string, batch []wake.Message) error {
	request := groupPrompt{Messages: map[string]map[string]any{}, asked: map[string]bool{}}
	for _, m := range batch {
		request.asked[m.ID] = true
	}
	unique := map[string]bool{}
	total := int64(0)
	for i, m := range batch {
		before := number(m.Cursor)
		if before == 0 || m.ID == "" {
			return errHistory
		}
		var h history
		if err := invoke(t.ctx, t.call, "context.get", map[string]any{"id": m.ID}, &h); err != nil {
			return err
		}
		if h.Messages == nil {
			return errHistory
		}
		if h.Quote != nil && (h.Quote.ID != m.ReplyTo || number(h.Quote.Cursor) == 0 || number(h.Quote.Cursor) >= before) {
			return errHistory
		}
		if h.Assistants == nil {
			h.Assistants = m.Assistants
		}
		discussion, invite := wake.Discussion(m, name, h.Assistants)
		if i == 0 {
			t.Invite = invite
		}
		question := map[string]any{"assistants": discussion.Assistants}
		if invite != nil {
			question["invite"] = discussion.Collaboration
			question["target"] = invite.Name
		}
		if files := t.remember(m); len(files) > 0 {
			question["files"] = files
		}
		var matched []wake.File
		for _, match := range h.Matches {
			if match.Cursor != "" && (number(match.Cursor) == 0 || number(match.Cursor) >= before) {
				continue
			}
			matched = append(matched, t.remember(match)...)
		}
		if len(matched) > 0 {
			question["matchedFiles"] = matched
		}
		// Keep the existing split rule for a combined set of explicitly
		// requested inputs. No bytes are fetched until a tool asks for them.
		for _, in := range candidates(m, h) {
			if !unique[in.ID] {
				total += in.Size
				unique[in.ID] = true
			}
		}
		request.add(t, question, m, h)
	}
	if len(batch) > 1 && (len(unique) > maxFiles || total > maxBytes) {
		return ErrSplit
	}
	t.Prompt = request.render(name, batch)
	return nil
}
