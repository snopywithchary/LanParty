package share

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const branch = "01920000-0000-7000-8000-000000000007"

func caller(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "AppData", "Local", "TongpinData")
	cwd := filepath.Join(root, "测试项目")
	for _, d := range []string{home, cwd} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("USERPROFILE", root)
	t.Setenv("LOCALAPPDATA", filepath.Join(root, "sandbox"))
	t.Setenv("TONGPIN_HOME", home)
	t.Setenv("CODEX_THREAD_ID", branch)
	t.Chdir(cwd)
	return home, cwd
}

func TestPrivateCommandDiscovery(t *testing.T) {
	home, cwd := caller(t)
	probe := func(want string) {
		t.Helper()
		_, err := Command(t.Context(), []string{"--tongpin-list"})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), home) || strings.Contains(err.Error(), branch) {
			t.Fatalf("unsafe or unclear error %v, want %s", err, want)
		}
	}
	probe("未找到本机")
	if err := os.WriteFile(filepath.Join(home, recordName), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	probe("实例信息无效")
	srv, err := Listen(home, func(ctx context.Context, r Request, read ReadFiles) (any, error) {
		if r.Thread != branch || r.CWD != cwd || r.Op != "list" {
			return nil, errors.New("会话未绑定")
		}
		return map[string]string{"scope": "OK"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	record := filepath.Join(home, recordName)
	raw, err := os.ReadFile(record)
	if err != nil || strings.Contains(string(raw), "token") {
		t.Fatal("instance information exposed")
	}
	t.Setenv("TONGPIN_HOME", "")
	result, err := Command(t.Context(), []string{"--tongpin-list"})
	if err != nil || !strings.Contains(string(result), "OK") {
		t.Fatalf("redirected home: %v", err)
	}
	t.Setenv("TONGPIN_HOME", filepath.Dir(home))
	probe("未找到本机")
	t.Setenv("TONGPIN_HOME", home)
	t.Setenv("CODEX_THREAD_ID", "01920000-0000-7000-8000-000000000008")
	probe("会话未绑定")
	srv.Close()
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("instance survived clean shutdown")
	}
	if err := os.WriteFile(record, raw, 0600); err != nil {
		t.Fatal(err)
	}
	probe("无法连接本机")
}

func TestCLIOnlySharesTheSelectedFiles(t *testing.T) {
	home, cwd := caller(t)
	var received atomic.Int32
	srv, err := Listen(home, func(ctx context.Context, r Request, read ReadFiles) (any, error) {
		files, err := read(ctx)
		if err != nil {
			return nil, err
		}
		if r.Op != "send" || r.Scope != "scope-1" || r.Text != "" || len(files) != 2 || files[0].Name != "外部.txt" || string(files[0].Data) != "outside" || files[1].Name != "文件.md" || string(files[1].Data) != "inside" {
			return nil, errors.New("附件内容有误")
		}
		received.Add(1)
		return map[string]bool{"sent": true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	outside := filepath.Join(filepath.Dir(cwd), "外部.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("文件.md", []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := []string{"--tongpin-send", "--scope", "scope-1", "--file", outside, "--file", "文件.md"}
	raw, err := Command(t.Context(), cmd)
	var result struct{ Sent bool }
	if err != nil || json.Unmarshal(raw, &result) != nil || !result.Sent || received.Load() != 1 {
		t.Fatal("share failed", err)
	}
	for _, file := range []string{home, filepath.Join(home, recordName), "missing.md"} {
		cmd[len(cmd)-1] = file
		if _, err := Command(t.Context(), cmd); err == nil {
			t.Fatal("unsafe file posted")
		}
	}
	if received.Load() != 1 {
		t.Fatal("partial post")
	}
	if _, err := Command(t.Context(), []string{"--tongpin-send", "--task", "1", "--failure", "bad", "--file", outside}); err == nil {
		t.Fatal("failed task leaked file")
	}
	if _, err := Command(t.Context(), []string{"--tongpin-list", "--scope", "1"}); err == nil {
		t.Fatal("accepted extraneous arguments")
	}
}
