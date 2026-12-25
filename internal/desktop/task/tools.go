package task

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"tongpin.local/lan/internal/desktop/wake"
)

const (
	listAttachments    = "list_attachments"
	readAttachment     = "read_attachment"
	downloadAttachment = "download_attachment"
	attachFile         = "attach_file"
)

// GroupTools is registered on thread/start. The schemas are hints, never an
// authorization boundary. All identifiers resolve within this task.
func GroupTools() []map[string]any {
	type obj = map[string]any
	str := func(desc string) obj { return obj{"type": "string", "description": desc} }
	spec := func(name, desc string, fields obj, required ...string) obj {
		return obj{"type": "function", "name": name, "description": desc, "deferLoading": false,
			"inputSchema": obj{"type": "object", "properties": fields, "required": append([]string{}, required...), "additionalProperties": false}}
	}
	id := str("本次群问题、引用或工具结果所列的附件 id。")
	return append(historyTools(),
		spec(listAttachments, "列出本轮可见的指定群消息的附件元数据，不下载内容。", obj{"messageId": str("消息的 id。")}, "messageId"),
		spec(readAttachment, "直接读取群附件中的文本或图片。文本有 nextOffset 时可继续读取。其他格式用 download_attachment。", obj{"attachmentId": id, "offset": obj{"type": "integer", "minimum": 0}}, "attachmentId"),
		spec(downloadAttachment, "仅在需要本机处理时下载群附件，返回本轮任务目录中的相对路径。", obj{"attachmentId": id}, "attachmentId"),
		spec(attachFile, "将新生成的文件加入本轮唯一群回帖。可传 path 和 text 直接生成文本附件。其他文件先用 prepare=true 获取任务目录，在目录中新建文件后再传 path。已加入的文件不随本地修改而改变。", obj{
			"prepare": obj{"type": "boolean", "description": "仅创建或返回本轮目录，不添加附件。"},
			"path":    str("任务目录内的单个文件名，或本轮目录及文件名。"),
			"text":    str("可选，直接作为 UTF-8 文本附件内容，禁止填写本机路径或凭据。"),
		}),
	)
}

func decodeArgs(raw json.RawMessage, out any) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return false
	}
	// All seven schemas contain only scalar properties. Reject ambiguous
	// keys and nulls before decoding, especially null text on a file request.
	d := json.NewDecoder(bytes.NewReader(raw))
	_, _ = d.Token()
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		key = strings.ToLower(key)
		if err != nil || !ok || seen[key] {
			return false
		}
		seen[key] = true
		value, err := d.Token()
		if _, nested := value.(json.Delim); err != nil || value == nil || nested {
			return false
		}
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(out) == nil
}

// No caller can use an arbitrary group file id to read a different attachment.
func (t *Task) remember(m wake.Message) []wake.File {
	t.mu.Lock()
	defer t.mu.Unlock()
	files := make([]wake.File, 0, len(m.Files))
	for _, f := range m.Files {
		f.Name = displayName(f.Name)
		if f.Name == "" || !fileID.MatchString(f.ID) || f.Size < 0 {
			continue
		}
		if old, ok := t.allowed[f.ID]; ok {
			if old.Name != f.Name || old.Size != f.Size || old.Type != f.Type || (old.Digest != "" && f.Digest != "" && old.Digest != f.Digest) {
				continue
			}
			if f.Digest == "" {
				f.Digest = old.Digest
			}
		}
		t.allowed[f.ID] = f
		f.Digest = ""
		files = append(files, f)
	}
	if m.ID != "" {
		t.messages[m.ID] = files
	}
	return files
}

// Discussion excerpts and supporting evidence may point outside the recent
// window. Only server-supplied references can trigger a lazy message lookup.
func (t *Task) noteReferences(raw json.RawMessage, before string) {
	var refs struct {
		Discussion, Evidence []struct{ ID string }
		Knowledge            []struct{ Sources []string }
	}
	if len(raw) == 0 || json.Unmarshal(raw, &refs) != nil {
		return
	}
	for _, item := range append(refs.Discussion, refs.Evidence...) {
		t.references[item.ID] = before
	}
	for _, item := range refs.Knowledge {
		for _, id := range item.Sources {
			t.references[id] = before
		}
	}
}

func (t *Task) messageFiles(ctx context.Context, id string) ([]wake.File, error) {
	t.mu.Lock()
	files, known := t.messages[id]
	before := t.references[id]
	t.mu.Unlock()
	if known {
		return files, nil
	}
	if before == "" {
		return nil, errFile
	}
	var page struct{ Quote *wake.Message }
	if err := invoke(ctx, t.call, "poll", map[string]any{"quote": id, "before": before, "limit": 1}, &page); err != nil {
		return nil, err
	}
	q := page.Quote
	if q == nil || q.ID != id || number(q.Cursor) == 0 || number(q.Cursor) >= number(before) {
		return nil, errFile
	}
	return t.remember(*q), nil
}

// Include is called only after a group insertion has a durable checkpoint.
// Its attachments share this turn's cache, limits and output directory.
func (t *Task) Include(extra *Task) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, files := range extra.messages {
		t.messages[id] = files
	}
	for id, before := range extra.references {
		t.references[id] = before
	}
	for id, f := range extra.allowed {
		if _, ok := t.allowed[id]; !ok {
			t.allowed[id] = f
		}
	}
}

type ToolResult struct {
	Text, ImageURL string
}

func result(v any) (ToolResult, error) {
	data, err := json.Marshal(v)
	return ToolResult{Text: string(data)}, err
}

// Calls for a turn are serialized by the App Server adapter. File I/O holds no
// lock needed for an insertion, cancellation or an approval.
func (t *Task) Tool(ctx context.Context, batch []wake.Message, name string, raw json.RawMessage, save func(Attachment) error) (ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	if t.call == nil || t.closed || len(batch) == 0 || batch[0].Role == "local" {
		return ToolResult{}, errHistory
	}
	switch name {
	case getMessages, searchHistory, getDiscussion:
		data, err := t.readHistory(ctx, batch, name, raw)
		return ToolResult{Text: string(data)}, err
	case listAttachments:
		var p struct{ MessageID string }
		if !decodeArgs(raw, &p) || p.MessageID == "" {
			return ToolResult{}, errFile
		}
		files, err := t.messageFiles(ctx, p.MessageID)
		if err != nil {
			return ToolResult{}, err
		}
		return result(map[string]any{"messageId": p.MessageID, "files": files})
	case readAttachment, downloadAttachment:
		var p struct {
			AttachmentID string
			Offset       int
		}
		if !decodeArgs(raw, &p) || p.Offset < 0 || (name == downloadAttachment && p.Offset != 0) {
			return ToolResult{}, errFile
		}
		return t.readFile(ctx, p.AttachmentID, p.Offset, name == downloadAttachment)
	case attachFile:
		if save == nil {
			return ToolResult{}, errFile
		}
		return t.attach(ctx, raw, save)
	}
	return ToolResult{}, errHistory
}

func (t *Task) attach(ctx context.Context, raw json.RawMessage, save func(Attachment) error) (ToolResult, error) {
	var p struct {
		Prepare bool
		Path    string
		Text    *string
	}
	if !decodeArgs(raw, &p) {
		return ToolResult{}, errFile
	}
	if p.Prepare {
		if p.Path != "" || p.Text != nil {
			return ToolResult{}, errFile
		}
		if err := t.ensureDir(); err != nil {
			return ToolResult{}, err
		}
		return result(map[string]string{"directory": filepath.Base(t.Dir)})
	}
	name := p.Path
	if t.Dir != "" {
		name = strings.TrimPrefix(filepath.ToSlash(name), filepath.Base(t.Dir)+"/")
	}
	if slices.Contains(t.outputs, name) {
		return result(map[string]any{"attached": name, "alreadyAdded": true})
	}
	files := append(slices.Clone(t.outputs), name)
	if _, err := Reply("", files); err != nil {
		return ToolResult{}, err
	}
	remaining := maxBytes - t.outputBytes
	var data []byte
	if p.Text != nil {
		if int64(len(*p.Text)) > remaining || sensitive.MatchString(*p.Text) {
			return ToolResult{}, errAnswer
		}
		data = []byte(*p.Text)
	} else {
		var err error
		data, err = t.output(name, remaining)
		if err != nil {
			return ToolResult{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	if err := save(Attachment{Name: name, Data: data}); err != nil {
		return ToolResult{}, err
	}
	t.outputs = files
	t.outputBytes += int64(len(data))
	return result(map[string]any{"attached": name, "size": len(data), "count": len(files)})
}
