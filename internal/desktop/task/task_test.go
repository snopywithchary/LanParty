package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tongpin.local/lan/internal/desktop/wake"
)

const (
	firstID  = "aaaaaaaaaaaaaaaaaaaaaa"
	secondID = "bbbbbbbbbbbbbbbbbbbbbb"
)

func question() wake.Message {
	return wake.Message{ID: "question", From: "甲", UID: "private-user", Role: "human", Cursor: "121", Text: "@助手 请阅读接口.md"}
}

func testTask(t *testing.T, callback Call) *Task {
	t.Helper()
	task, err := Prepare(t.Context(), t.TempDir(), "助手", []wake.Message{question()}, func(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		if op == "context.get" {
			return json.RawMessage(`{"messages":[]}`), nil
		}
		if callback == nil {
			t.Fatal("unexpected operation", op)
		}
		return callback(ctx, op, raw)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = task.Close() })
	if err := task.ensureDir(); err != nil {
		t.Fatal(err)
	}
	return task
}

func writeLocal(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func readLocal(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func tool(t *testing.T, task *Task, batch []wake.Message, name string, args any) ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Tool(t.Context(), batch, name, raw, nil)
	if err != nil {
		t.Fatal(name, err)
	}
	return result
}

func attachAndUpload(ctx context.Context, t *Task, names ...string) ([]string, error) {
	var files []Attachment
	for _, name := range names {
		raw, _ := json.Marshal(map[string]string{"path": name})
		_, err := t.Tool(ctx, []wake.Message{question()}, attachFile, raw, func(a Attachment) error { files = append(files, a); return nil })
		if err != nil {
			return nil, err
		}
	}
	return Share(ctx, t.call, "", files)
}

func TestContextAndPagination(t *testing.T) {
	root := t.TempDir()
	m := question()
	m.ReplyTo = "old"
	data := append(bytes.Repeat([]byte("a"), chunk), []byte("原版")...)
	old := wake.Message{ID: "old", Cursor: "120", Role: "human", From: "乙", Text: "旧引用", UID: "private-user"}
	future := wake.Message{ID: "later", Cursor: "122", From: "乙", Text: "未来资料"}
	file := wake.File{ID: firstID, Name: "../接口.md", Size: int64(len(data))}
	fetched := 0
	task, err := Prepare(t.Context(), root, "助手", []wake.Message{m}, func(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		var d struct {
			ID, Before   string
			Index, Limit int
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		switch op {
		case "context.get":
			if d.ID != m.ID {
				t.Fatal("wrong question")
			}
			return json.Marshal(history{Messages: []wake.Message{old, future}, Quote: &old, Matches: []wake.Message{{From: "乙", Files: []wake.File{file}}}, Next: "120",
				Assistants: []wake.Member{{Name: "资料助手", UID: "private-assistant", Role: "bot", Project: "接口工程"}},
				Reference:  json.RawMessage(`{"knowledge":[{"version":1,"text":"旧知识"}],"summary":{"actions":[]}}`)})
		case "fileGet":
			if d.ID != firstID || d.Index != fetched {
				t.Fatal("wrong attachment")
			}
			fetched++
			return json.Marshal(map[string]string{"data": encoding.EncodeToString(data[d.Index*chunk : min((d.Index+1)*chunk, len(data))])})
		case "poll":
			if d.Before != "120" || d.Limit != 100 {
				t.Fatal("pagination escaped current time")
			}
			return json.Marshal(history{Messages: []wake.Message{{Cursor: "119", Text: "早期消息"}, old, future}})
		default:
			t.Fatal("unexpected action", op)
			return nil, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	page := task.Prompt
	for _, expected := range []string{"接口工程", "旧知识", "旧引用", firstID, "接口.md", "get_group_messages", "get_discussion", "search_group_history", `"earlierCursor":"120"`} {
		if !strings.Contains(page, expected) {
			t.Fatal("missing inline context", expected)
		}
	}
	for _, hidden := range []string{"private-user", "private-assistant", "未来资料", root, "../"} {
		if strings.Contains(page, hidden) {
			t.Fatal("private or future context leaked")
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 || fetched != 0 {
		t.Fatal("context created files or eagerly fetched group bytes")
	}
	page = tool(t, task, []wake.Message{m}, getMessages, map[string]any{"cursor": "120", "limit": 100}).Text
	if !strings.Contains(page, "早期消息") || strings.Contains(page, "旧引用") || strings.Contains(page, "未来资料") {
		t.Fatal("wrong history window")
	}
	args := map[string]string{"attachmentId": firstID}
	read := tool(t, task, []wake.Message{m}, readAttachment, args)
	if task.Dir != "" || fetched != 2 || !strings.Contains(read.Text, "nextOffset") {
		t.Fatal("inline text was not paged in memory")
	}
	download := tool(t, task, []wake.Message{m}, downloadAttachment, args)
	if fetched != 2 || !strings.Contains(download.Text, "input-1.md") || !bytes.Equal(readLocal(t, task.Dir, "input-1.md"), data) {
		t.Fatal("download did not reuse validated bytes")
	}
	if err = task.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(task.Dir); !os.IsNotExist(err) {
		t.Fatal("task data not cleaned")
	}
}

func TestGroupingAndSplit(t *testing.T) {
	m := question()
	b := m
	b.ID = "other"
	b.Cursor = "123"
	c := b
	c.ID = "third"
	batch := []wake.Message{m, b, c}
	groups, err := ParseGroups("[[2],[3,1]]", batch)
	if err != nil || !reflect.DeepEqual(groups, [][]string{{"question", "third"}, {"other"}}) {
		t.Fatal("bad ordering", err)
	}
	for _, raw := range []string{"null", "[]", "[[1,2]]", "[[1],[1,2,3]]", "[[0,1,2]]", "[[1,2,3],[]]", "[[1,2,3.0]]"} {
		if _, err := ParseGroups(raw, batch); err == nil {
			t.Fatal("accepted bad grouping", raw)
		}
	}
	if strings.Contains(GroupPrompt(batch), m.UID) {
		t.Fatal("identity in grouping prompt")
	}
	m.Files = []wake.File{{ID: firstID, Size: maxBytes, Name: "大文件"}}
	b.Files = []wake.File{{ID: secondID, Size: 1, Name: "单字节"}}
	root := t.TempDir()
	_, err = Prepare(t.Context(), root, "助手", []wake.Message{m, b}, func(_ context.Context, op string, _ json.RawMessage) (json.RawMessage, error) {
		if op != "context.get" {
			t.Fatal("oversized group downloaded data")
		}
		return json.RawMessage(`{"messages":[]}`), nil
	})
	if !errors.Is(err, ErrSplit) {
		t.Fatal("did not split group", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("failed preparation leaked files")
	}
}

func TestValidateAnswer(t *testing.T) {
	for _, text := range []string{"", "password=abcdefghij", "Bearer abcdefghij", strings.Repeat("😀", 2001)} {
		if _, err := Reply(text, nil); err == nil {
			t.Fatal("unsafe reply")
		}
	}
	for _, files := range [][]string{{"..\\a.txt"}, {"a/b"}, {"image-1.png"}, {"input-4.bin"}, {".gitignore"}, {"NUL.md"}, {"A", "a"}, {"1", "2", "3", "4", "5", "6", "7"}} {
		if _, err := Reply("", files); err == nil {
			t.Fatal("unsafe file list", files)
		}
	}
	for _, text := range []string{"普通回答", `{"text":"回答","files":["附件.md"]}`, `{"example":true}`} {
		a, err := Reply(text, nil)
		if err != nil || a.Text != text || len(a.Files) != 0 {
			t.Fatal("body interpreted as instructions")
		}
	}
	if _, err := Reply("", []string{"结果.png"}); err != nil {
		t.Fatal("attachment-only answer blocked")
	}
}

func TestUploadFailureDropsEveryReservation(t *testing.T) {
	var started, put, dropped int
	task := testTask(t, func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		switch op {
		case "fileStart":
			started++
			return json.Marshal(map[string]string{"id": []string{firstID, secondID}[started-1]})
		case "filePut":
			put++
			if put == 3 {
				return nil, errors.New("offline")
			}
		case "fileDrop":
			dropped++
		default:
			t.Fatal("unexpected operation", op)
		}
		return nil, nil
	})
	writeLocal(t, task.Dir, "第一份.md", bytes.Repeat([]byte(" "), chunk+1))
	writeLocal(t, task.Dir, "第二份.md", []byte("内容"))
	ids, err := attachAndUpload(t.Context(), task, "第一份.md", "第二份.md")
	if err == nil || len(ids) != 0 || started != 2 || put != 3 || dropped != 2 {
		t.Fatalf("invalid rollback %d %d %d: %v", started, put, dropped, err)
	}
	if err = task.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRejectOutputHardLink(t *testing.T) {
	task := testTask(t, nil)
	outside := filepath.Join(filepath.Dir(task.Dir), "原件")
	writeLocal(t, filepath.Dir(task.Dir), "原件", []byte("原始资料"))
	if err := os.Link(outside, filepath.Join(task.Dir, "链接")); err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skip("当前环境未授权创建硬链接")
		}
		t.Fatal(err)
	}
	if _, err := attachAndUpload(t.Context(), task, "链接"); err == nil {
		t.Fatal("hard link accepted")
	}
	_ = task.Close()
	if string(readLocal(t, filepath.Dir(task.Dir), "原件")) != "原始资料" {
		t.Fatal("linked original changed")
	}
}

func TestRejectUnsafeOutputAndKeepUnrelatedFiles(t *testing.T) {
	task := testTask(t, nil)
	writeLocal(t, task.Dir, "无关", []byte("保留"))
	writeLocal(t, task.Dir, "凭据.txt", []byte("token=synthetic-long-value"))
	for _, file := range []string{"凭据.txt", "缺失"} {
		if _, err := attachAndUpload(t.Context(), task, file); err == nil {
			t.Fatal("unsafe file accepted")
		}
	}
	_ = task.Close()
	if string(readLocal(t, task.Dir, "无关")) != "保留" {
		t.Fatal("unrelated file changed")
	}
}

func TestGroupedQuestionsKeepSameNameVersionsSeparate(t *testing.T) {
	first := question()
	second := first
	second.ID, second.Cursor = "new-question", "123"
	task, err := Prepare(t.Context(), t.TempDir(), "助手", []wake.Message{first, second}, func(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		var req struct{ ID string }
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		switch op {
		case "context.get":
			id := firstID
			if req.ID == second.ID {
				id = secondID
			}
			return json.Marshal(history{Messages: []wake.Message{}, Matches: []wake.Message{{Files: []wake.File{{ID: id, Name: "接口.md", Size: 1}}}}})
		case "fileGet":
			return json.Marshal(map[string]string{"data": encoding.EncodeToString([]byte(req.ID[:1]))})
		default:
			t.Fatal("unexpected operation")
			return nil, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	var page struct {
		Questions []struct {
			MatchedFiles []wake.File
			Source       string
		}
	}
	data := task.Prompt[strings.LastIndex(task.Prompt, "\n")+1:]
	if err = json.Unmarshal([]byte(data), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Questions) != 2 || len(page.Questions[0].MatchedFiles) != 1 || len(page.Questions[1].MatchedFiles) != 1 || page.Questions[0].MatchedFiles[0].ID != firstID || page.Questions[1].MatchedFiles[0].ID != secondID || page.Questions[0].Source == page.Questions[1].Source || task.Dir != "" {
		t.Fatal("confused same-name versions")
	}
	for _, id := range []string{firstID, secondID} {
		res := tool(t, task, []wake.Message{first, second}, readAttachment, map[string]string{"attachmentId": id})
		if !strings.Contains(res.Text, `"text":"`+id[:1]+`"`) {
			t.Fatal("wrong version")
		}
	}
}

func TestUploadSuccessAndLimits(t *testing.T) {
	started := 0
	task := testTask(t, func(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
		if op == "fileStart" {
			started++
			return json.Marshal(map[string]string{"id": firstID})
		}
		if op != "filePut" {
			t.Fatal("unexpected upload operation", op)
		}
		return nil, nil
	})
	writeLocal(t, task.Dir, "大文件", nil)
	if err := os.Truncate(filepath.Join(task.Dir, "大文件"), maxBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := attachAndUpload(t.Context(), task, "大文件"); err == nil || started != 0 {
		t.Fatal("oversized output accepted")
	}
	writeLocal(t, task.Dir, "结果.md", []byte("合法内容"))
	ids, err := attachAndUpload(t.Context(), task, "结果.md")
	if err != nil || len(ids) != 1 || ids[0] != firstID || started != 1 {
		t.Fatal("upload failed", err)
	}
	if err := task.Close(); err != nil {
		t.Fatal("validated outputs, including oversized files, must be cleaned", err)
	}
}

func TestKeepReplacedTaskFiles(t *testing.T) {
	task := testTask(t, nil)
	if err := task.write("input-1.txt", []byte("仅供阅读")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(task.Dir, "input-1.txt"), filepath.Join(task.Dir, "答复.md")); err != nil {
		t.Fatal(err)
	}
	writeLocal(t, task.Dir, "input-1.txt", []byte("用户新建文件"))
	if _, err := attachAndUpload(t.Context(), task, "答复.md"); err == nil {
		t.Fatal("renamed input accepted")
	}
	_ = task.Close()
	if string(readLocal(t, task.Dir, "input-1.txt")) != "用户新建文件" {
		t.Fatal("removed replacement")
	}
}
