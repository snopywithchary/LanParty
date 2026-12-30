// Package cli finds a local native Codex CLI and owns its child processes.
package cli

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Info struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Source  string `json:"source"`
}

const Manual = "手动指定"

type candidate struct{ path, source string }

var (
	versionPattern  = regexp.MustCompile(`(?im)^codex(?:-cli)?\s+([0-9]+\.[0-9]+\.[0-9]+(?:[-+][a-zA-Z0-9.+-]+)?)\s*$`)
	errIncompatible = errors.New("所选 CLI 版本不可用")
	errProbe        = errors.New("无法运行 Codex CLI，请检查本机安装或选择其他 CLI")
	errNotFound     = errors.New("未找到可用的 Codex CLI，请安装 Codex Desktop 或指定 CLI 的完整路径")
)

func Resolve(manual string) (Info, error) {
	return ResolveForProject(context.Background(), manual, "")
}

// ResolveManual never falls back to a different installation.
func ResolveManual(ctx context.Context, path, project string) (Info, error) {
	return resolve(ctx, path, project, probe)
}

// ResolveForProject excludes both the project path and its resolved target.
// Discovery is lazy: a working manual or running CLI avoids registry/PATH scans.
func ResolveForProject(ctx context.Context, manual, project string) (Info, error) {
	return resolve(ctx, manual, project, probe, running, registered, cached, fromPath)
}

// ResolveSummary uses the same trusted installations as the assistant, but
// the isolated executor checks its own capabilities without starting a thread.
func ResolveSummary(ctx context.Context, manual string, check func(context.Context, string) (string, error)) (Info, error) {
	if strings.TrimSpace(manual) != "" {
		return resolve(ctx, manual, "", check)
	}
	return resolve(ctx, "", "", check, running, registered, cached, fromPath)
}

func resolve(ctx context.Context, manual, project string, check func(context.Context, string) (string, error), sources ...func() []candidate) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	var actual string
	if project != "" {
		project = filepath.Clean(project)
		actual = finalPath(project, true)
		if actual == "" {
			return Info{}, errors.New("无法核验项目目录")
		}
	}
	manual = strings.TrimSpace(manual)
	if len(manual) >= 2 && manual[0] == '"' && manual[len(manual)-1] == '"' {
		manual = manual[1 : len(manual)-1]
	}
	first := func() []candidate { return []candidate{{filepath.FromSlash(manual), Manual}} }
	seen := make(map[string]bool)
	failure := errNotFound
	for _, source := range append([]func() []candidate{first}, sources...) {
		if err := ctx.Err(); err != nil {
			return Info{}, err
		}
		for _, item := range source() {
			if err := ctx.Err(); err != nil {
				return Info{}, err
			}
			if inside(project, item.path) || inside(actual, item.path) {
				continue
			}
			paths := []string{item.path}
			if strings.EqualFold(filepath.Ext(item.path), ".js") {
				paths = npmExecutables(item.path)
			}
			for _, path := range paths {
				if inside(project, path) || inside(actual, path) {
					continue
				}
				exe := safeExecutable(path)
				key := strings.ToLower(exe)
				if exe == "" || seen[key] || inside(actual, exe) {
					continue
				}
				seen[key] = true
				version, err := check(ctx, exe)
				if ctx.Err() != nil {
					return Info{}, ctx.Err()
				}
				if err == nil {
					return Info{Path: exe, Version: version, Source: item.source}, nil
				}
				if errors.Is(err, errIncompatible) {
					failure = errIncompatible
				} else if failure == errNotFound {
					failure = errProbe
				}
			}
		}
	}
	return Info{}, failure
}

func inside(root, path string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

// TrustedProgram applies the same local-path and project exclusions to ACP
// entry points, including the Node host used by packaged JS adapters.
func TrustedProgram(project, path string) bool {
	if path == "" || !strings.EqualFold(finalPath(path, false), path) {
		return false
	}
	if project == "" {
		return true
	}
	root := finalPath(filepath.Clean(project), true)
	return root != "" && !inside(root, path) && !inside(project, path)
}

// The non-interactive version check does not open a thread nor start a turn.
func probe(ctx context.Context, exe string) (string, error) {
	output, err := runProbe(ctx, exe, "--version")
	if err != nil {
		return "", err
	}
	version := versionPattern.FindStringSubmatch(output)
	if version == nil {
		return "", errProbe
	}
	return version[1], nil
}

func runProbe(parent context.Context, exe string, args ...string) (string, error) {
	if err := parent.Err(); err != nil {
		return "", err
	}
	var output probeOutput
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	cmd.Stdout, cmd.Stderr = &output, &output
	p, err := Start(cmd)
	if err != nil {
		return "", errProbe
	}
	// Windows may hold CreateProcess for executable inspection. The CLI
	// cannot answer while its primary thread is still suspended.
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { p.Kill() })
	defer stop()
	if err = p.Wait(); err != nil || ctx.Err() != nil {
		return "", errProbe
	}
	return string(output), nil
}

type probeOutput []byte

func (b *probeOutput) Write(p []byte) (int, error) {
	*b = append(*b, p[:min(len(p), 256*1024-len(*b))]...)
	return len(p), nil
}
