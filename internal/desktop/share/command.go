package share

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"tongpin.local/lan/internal/desktop/task"
)

type Request struct {
	Op, Thread, CWD, Scope, Task, Text, Failure string
	To                                          []string
	Count                                       int
}

var threadID = regexp.MustCompile("^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$")
var badFailure = errors.New("任务失败时只能发送一行简短原因，不附文件或点名。")

func (r Request) validate() error {
	if !threadID.MatchString(r.Thread) || !filepath.IsAbs(r.CWD) || len(r.To) > 48 || r.Count < 0 || len(r.Task) > 128 || len(r.Scope) > 128 || r.Scope != "" && r.Task != "" {
		return invalid
	}
	if r.Count > 6 {
		return errors.New("每条消息最多 6 个附件。")
	}
	if r.Op == "send" {
		if r.Failure != "" {
			if r.Task == "" || r.Text != "" || r.Count != 0 || len(r.To) > 0 || strings.TrimSpace(r.Failure) == "" || strings.ContainsAny(r.Failure, "\r\n@") || len(utf16.Encode([]rune(r.Failure))) > 240 {
				return badFailure
			}
		} else if strings.TrimSpace(r.Text) == "" && r.Count == 0 {
			return errors.New("请填写发送内容或指定附件。")
		}
		return nil
	}
	if r.Text != "" || r.Failure != "" || len(r.To) > 0 || r.Count != 0 {
		return invalid
	}
	if r.Op == "list" && r.Scope == "" && r.Task == "" || r.Op == "plan" && r.Scope != "" || r.Op == "cancel" && r.Task != "" {
		return nil
	}
	return invalid
}

func parse(args []string) (Request, []string, error) {
	var r Request
	if len(args) == 0 || len(args)%2 != 1 || !strings.HasPrefix(args[0], "--tongpin-") {
		return r, nil, invalid
	}
	r.Op = strings.TrimPrefix(args[0], "--tongpin-")
	r.Thread = strings.ToLower(os.Getenv("CODEX_THREAD_ID"))
	if r.Thread == "" {
		r.Thread = strings.ToLower(os.Getenv("CODEX_SESSION_ID"))
	}
	if !threadID.MatchString(r.Thread) {
		return r, nil, errors.New("未识别到 Codex 会话，请在已绑定的助手会话中操作。")
	}
	cwd, err := os.Getwd()
	if err == nil {
		r.CWD, err = filepath.EvalSymlinks(cwd)
	}
	if err != nil {
		return r, nil, errors.New("无法核对原工作目录。")
	}
	var files []string
	seen := map[string]bool{}
	for i := 1; i < len(args); i += 2 {
		flag, value := args[i], args[i+1]
		if flag != "--text" && strings.TrimSpace(value) == "" || flag != "--file" && flag != "--to" && seen[flag] {
			return r, nil, invalid
		}
		seen[flag] = true
		switch flag {
		case "--scope":
			r.Scope = value
		case "--task":
			r.Task = value
		case "--text":
			r.Text = value
		case "--failure":
			r.Failure = value
		case "--to":
			r.To = append(r.To, strings.TrimPrefix(strings.TrimSpace(value), "@"))
		case "--file":
			files = append(files, value)
		default:
			return r, nil, invalid
		}
	}
	r.Count = len(files)
	if r.Op != "send" && seen["--text"] || r.Failure != "" && seen["--text"] {
		return r, nil, invalid
	}
	return r, files, r.validate()
}

func Command(parent context.Context, args []string) (json.RawMessage, error) {
	req, paths, err := parse(args)
	if err != nil {
		return nil, err
	}
	info, dir, err := discover()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 4*time.Minute)
	defer cancel()
	c, err := info.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer c.CloseNow()
	if wsjson.Write(ctx, c, req) != nil {
		return nil, uncertain
	}
	var result reply
	if wsjson.Read(ctx, c, &result) != nil {
		return nil, uncertain
	}
	if result.Ready {
		if req.Op != "send" || len(paths) == 0 {
			return nil, invalid
		}
		docs, err := task.ReadSelected(ctx, dir, paths)
		if err != nil {
			return nil, err
		}
		list := make([]fileHeader, len(docs))
		for i, f := range docs {
			list[i] = fileHeader{Name: f.Name, Size: len(f.Data)}
		}
		if wsjson.Write(ctx, c, list) != nil {
			return nil, uncertain
		}
		for _, f := range docs {
			if c.Write(ctx, websocket.MessageBinary, f.Data) != nil {
				return nil, uncertain
			}
		}
		result = reply{}
		if wsjson.Read(ctx, c, &result) != nil {
			return nil, uncertain
		}
	}
	if result.Error != "" {
		return nil, errors.New(result.Error)
	}
	if len(result.Value) == 0 || string(result.Value) == "null" {
		return nil, uncertain
	}
	return result.Value, nil
}
