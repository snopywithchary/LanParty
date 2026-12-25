package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Redirected TEMP and 8.3 aliases are intentionally rejected for executables.
// Use the physical location when constructing a trusted fixture.
func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir := finalPath(t.TempDir(), true)
	if dir == "" {
		t.Fatal("cannot resolve temporary directory")
	}
	return dir
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStoreRelocationAndDesktopParent(t *testing.T) {
	const pkg = `OpenAI.Codex_26.1200.10.0_x64__2p2nqsd0c76g0`
	const parent = `C:\Program Files\WindowsApps\` + pkg + `\app\Codex.exe`
	const src = `C:\Program Files\WindowsApps\` + pkg + `\app\resources\codex.exe`
	const dst = `D:\WindowsApps\` + pkg + `\app\resources\codex.exe`
	const cache = `C:\user\OpenAI\Codex\bin`
	if !sameStorePackage(src, dst) || !isDesktopCLI(parent, dst, cache) || !isDesktopCLI(parent, cache+`\0123456789abcdef\codex.exe`, cache) {
		t.Fatal("genuine Desktop CLI rejected")
	}
	for _, path := range []string{
		strings.Replace(dst, "26.1200", "26.1100", 1),
		strings.Replace(dst, "WindowsApps", `temp\WindowsApps`, 1),
		strings.Replace(dst, "resources", "other", 1),
		strings.Replace(dst, "2p2nqsd0c76g0", "notopenai", 1),
		cache + `\invalid\codex.exe`,
	} {
		if sameStorePackage(src, path) || isDesktopCLI(parent, path, cache) {
			t.Fatalf("trusted %s", path)
		}
	}
	if isDesktopCLI(`C:\other\app\Codex.exe`, dst, cache) {
		t.Fatal("untrusted parent")
	}
}

func TestDiscoveryOrderProjectExclusionAndDedup(t *testing.T) {
	root := physicalTempDir(t)
	project := filepath.Join(root, "project")
	bad := write(t, filepath.Join(project, "bin", "codex.exe"), "")
	old := write(t, filepath.Join(root, "old", "codex.exe"), "")
	good := write(t, filepath.Join(root, "中文 CLI", "codex.exe"), "")
	t.Setenv("PATH", strings.Join([]string{"", ".", "bin", project, filepath.Dir(bad), filepath.Dir(old), filepath.Dir(good)}, ";"))
	var tried []string
	check := func(ctx context.Context, path string) (string, error) {
		tried = append(tried, path)
		if path == old {
			return "", errIncompatible
		}
		return "1.0.0", nil
	}
	fail := func() []candidate { t.Fatal("called late discovery source"); return nil }
	info, err := resolve(context.Background(), good, project, check, fail)
	if err != nil || info.Source != Manual || !slices.Equal(tried, []string{good}) {
		t.Fatalf("manual %+v %v %v", info, err, tried)
	}
	tried = nil
	info, err = resolve(context.Background(), bad, project, check, func() []candidate { return []candidate{{old, "running"}} }, fromPath, fail)
	if err != nil || info.Source != "PATH" || !slices.Equal(tried, []string{old, good}) {
		t.Fatalf("fallback %+v %v %v", info, err, tried)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = resolve(ctx, good, project, check, fail); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRejectedPaths(t *testing.T) {
	for _, path := range []string{`codex.exe`, `..\codex.exe`, `C:codex.exe`, `\\server\tools\codex.exe`, `C:\tmp\..\codex.exe`, `C:\tmp\codex.exe:stream`, `C:\tmp\NUL\codex.exe`, `C:\dir.\codex.exe`} {
		if validPath(path) {
			t.Fatal("unsafe path", path)
		}
	}
	root := physicalTempDir(t)
	for _, file := range []string{"node.exe", "codex.cmd", `OpenAI.Codex_1\app\Codex.exe`} {
		if safeExecutable(write(t, filepath.Join(root, file), "")) != "" {
			t.Fatal("wrong binary", file)
		}
	}
	if stdioPattern.MatchString("--stdio-other") || !stdioPattern.MatchString("  --stdio\n") {
		t.Fatal("invalid option detection")
	}
}

func TestCacheAndNPM(t *testing.T) {
	root := physicalTempDir(t)
	t.Setenv("LOCALAPPDATA", root)
	cache := cacheRoot()
	old := write(t, filepath.Join(cache, "0000000000000000", "codex.exe"), "")
	newer := write(t, filepath.Join(cache, "1111111111111111", "codex.exe"), "")
	write(t, filepath.Join(cache, "not-a-hash", "codex.exe"), "")
	if err := os.Chtimes(old, time.Now(), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if items := cached(); len(items) != 3 || items[0].path != newer || items[1].path != old || items[2].path != filepath.Join(cache, "codex.exe") {
		t.Fatalf("cache %v", items)
	}
	pkg := filepath.Join(root, "node_modules", "@openai", "codex")
	js := write(t, filepath.Join(pkg, "bin", "codex.js"), "throw Error('do not execute')")
	manifest := write(t, filepath.Join(pkg, "package.json"), `{"name":"@openai/codex","bin":{"codex":"another.js"}}`)
	if paths := npmExecutables(js); len(paths) != 0 {
		t.Fatal("invalid npm bin accepted")
	}
	write(t, manifest, `{"name":"@openai/codex","bin":{"codex":"./bin/codex.js"}}`)
	options := npmExecutables(js)
	if len(options) != 3 {
		t.Fatalf("unexpected npm candidates %v", options)
	}
	native := write(t, options[1], "")
	t.Setenv("PATH", root)
	info, err := resolve(context.Background(), "", "", func(_ context.Context, path string) (string, error) {
		if path != native {
			t.Fatalf("would have run %s", path)
		}
		return "1.0.0", nil
	}, fromPath)
	if err != nil || info.Source != "npm" || info.Path != native {
		t.Fatal(info, err)
	}
}
