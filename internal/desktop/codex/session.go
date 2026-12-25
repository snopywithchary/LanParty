package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

func (cfg Config) Check(ctx context.Context, id string) error {
	if id != "" {
		_, err := cfg.Inspect(ctx, id)
		return err
	}
	return cfg.withServer(ctx, func(Call) error { return nil })
}

func (cfg Config) Inspect(ctx context.Context, id string) (Thread, error) {
	var thread Thread
	err := cfg.withServer(ctx, func(call Call) error {
		var err error
		thread, err = cfg.inspect(ctx, call, id)
		return err
	})
	return thread, err
}

func (cfg Config) inspect(ctx context.Context, call Call, id string) (Thread, error) {
	if id == "" {
		return Thread{}, ErrSession
	}
	var result struct{ Thread Thread }
	if err := call(ctx, "thread/read", object{"threadId": id, "includeTurns": false}, &result); err != nil {
		return Thread{}, err
	}
	t := result.Thread
	if t.ID != id {
		return Thread{}, ErrSession
	}
	cwd, err := filepath.EvalSymlinks(t.CWD)
	if err != nil || !filepath.IsAbs(t.CWD) || !sameProject(cwd, cfg.CWD) {
		return Thread{}, ErrProject
	}
	t.CWD = cwd
	return t, nil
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

// Prepare either checks the assistant's saved thread or starts a blank one.
// Only thread/start can install the group tools.
func (cfg Config) Prepare(ctx context.Context, mode, id, name string) (string, error) {
	if cfg.CWD == "" {
		return "", ErrProject
	}
	return cfg.prepare(ctx, mode, id, name, nil)
}

func (cfg Config) prepare(ctx context.Context, mode, id, name string, plan *CopyPlan) (string, error) {
	var created string
	err := cfg.withServer(ctx, func(call Call) error {
		if mode == "managed" {
			if _, err := cfg.inspect(ctx, call, id); err != nil {
				return err
			}
			created = id
			return nil
		}
		if mode != "new" || id != "" {
			return ErrSession
		}
		params := object{"cwd": cfg.CWD, "ephemeral": false}
		if cfg.DeveloperInstructions != "" {
			params["developerInstructions"] = cfg.DeveloperInstructions
		}
		if len(cfg.DynamicTools) > 0 {
			params["dynamicTools"] = cfg.DynamicTools
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var result struct{ Thread Thread }
		if err := call(ctx, "thread/start", params, &result); err != nil {
			return errors.Join(ErrPrepareUnknown, err)
		}
		if result.Thread.ID == "" || !sameProject(result.Thread.CWD, cfg.CWD) {
			return ErrPrepareUnknown
		}
		created = result.Thread.ID
		if plan != nil {
			if strings.EqualFold(created, plan.source) {
				return ErrPrepareUnknown
			}
			if err := plan.inject(ctx, call, created); err != nil {
				// The new thread exists. Never bind it blank or retry an uncertain write.
				return errors.Join(ErrPrepareUnknown, err)
			}
		}
		// Naming is cosmetic and must never trigger another creation.
		if name != "" {
			_ = call(ctx, "thread/name/set", object{"threadId": created, "name": "同频 · " + name}, &struct{}{})
		}
		return nil
	})
	return created, err
}
