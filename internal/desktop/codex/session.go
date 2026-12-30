package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

var (
	ErrProject        = errors.New("会话与项目目录不匹配，请核对项目目录")
	ErrSession        = errors.New("助手会话或状态异常，已停止投递")
	ErrPrepareUnknown = errors.New("创建助手会话的结果不明，请在 Codex 核对，避免重复创建")
)

// Never use a thread's preview as its title. It can contain a private message.
type Thread struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	CWD  string `json:"cwd"`
}

func sameProject(actual, expected string) bool {
	if !filepath.IsAbs(actual) {
		return false
	}
	a, err := os.Stat(actual)
	if err != nil || !a.IsDir() {
		return false
	}
	if expected == "" {
		return true
	}
	b, err := os.Stat(expected)
	return err == nil && os.SameFile(a, b)
}

func (cfg Config) Check(ctx context.Context, id string) error {
	if id == "" {
		return cfg.CheckACP(ctx)
	}
	_, err := cfg.Inspect(ctx, id)
	return err
}
func (cfg Config) Prepare(ctx context.Context, mode, id, name string) (string, error) {
	if cfg.CWD == "" {
		return "", ErrProject
	}
	if mode == "managed" && id != "" {
		_, err := cfg.Inspect(ctx, id)
		return id, err
	}
	if mode != "new" || id != "" {
		return "", ErrSession
	}
	return cfg.newACP(ctx, name)
}
