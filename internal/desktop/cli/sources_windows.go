package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	packageFamily = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPackageFamilyName")
	cacheHash     = regexp.MustCompile(`(?i)^[a-f0-9]{16,64}$`)
)

// Only query executable paths and the desktop parent's package identity.
// Process command lines may contain private prompts and credentials.
func imagePath(pid uint32, desktop bool) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	if desktop {
		var name [256]uint16
		size := uint32(len(name))
		status, _, _ := packageFamily.Call(uintptr(h), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&name[0])))
		if status != 0 || !strings.EqualFold(windows.UTF16ToString(name[:]), "OpenAI.Codex_2p2nqsd0c76g0") {
			return ""
		}
	}
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func isDesktopCLI(parent, child, cache string) bool {
	name := filepath.Base(parent)
	app := filepath.Dir(parent)
	if (!strings.EqualFold(name, "Codex.exe") && !strings.EqualFold(name, "ChatGPT.exe")) ||
		!strings.EqualFold(filepath.Base(app), "app") || !storeRoot.MatchString(filepath.Dir(app)) {
		return false
	}
	if sameStorePackage(filepath.Join(app, "resources", "codex.exe"), child) {
		return true
	}
	if cache == "" || !strings.EqualFold(filepath.Base(child), "codex.exe") {
		return false
	}
	dir := filepath.Dir(child)
	return strings.EqualFold(dir, cache) || cacheHash.MatchString(filepath.Base(dir)) && strings.EqualFold(filepath.Dir(dir), cache)
}

func running() []candidate {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	cache := cacheRoot()
	var paths []candidate
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(h, &e); err == nil; err = windows.Process32Next(h, &e) {
		if !strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), "codex.exe") {
			continue
		}
		if parent := imagePath(e.ParentProcessID, true); parent != "" {
			child := imagePath(e.ProcessID, false)
			if isDesktopCLI(parent, child, cache) {
				paths = append(paths, candidate{child, "运行中的 Codex Desktop CLI"})
			}
		}
	}
	return paths
}

func packageVersion(root string) [4]int {
	var version [4]int
	for i, part := range strings.Split(storeRoot.FindStringSubmatch(root)[1], ".") {
		version[i], _ = strconv.Atoi(part)
	}
	return version
}

func registered() []candidate {
	const key = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`
	packages, err := registry.OpenKey(registry.CURRENT_USER, key, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer packages.Close()
	names, err := packages.ReadSubKeyNames(-1)
	if err != nil {
		return nil
	}
	var roots []string
	for _, name := range names {
		if !strings.HasPrefix(strings.ToLower(name), "openai.codex_") {
			continue
		}
		k, err := registry.OpenKey(packages, name, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		root, kind, err := k.GetStringValue("PackageRootFolder")
		k.Close()
		if err == nil && kind == registry.SZ && storeRoot.MatchString(root) && strings.EqualFold(filepath.Base(root), name) {
			roots = append(roots, root)
		}
	}
	slices.SortFunc(roots, func(a, b string) int {
		av, bv := packageVersion(a), packageVersion(b)
		return slices.Compare(bv[:], av[:])
	})
	var paths []candidate
	for _, root := range roots {
		paths = append(paths, candidate{filepath.Join(root, "app", "resources", "codex.exe"), "Codex Desktop 内置 CLI"})
	}
	return paths
}

func cacheRoot() string {
	local := os.Getenv("LOCALAPPDATA")
	if !validPath(local) {
		return ""
	}
	return filepath.Join(local, "OpenAI", "Codex", "bin")
}

func cached() []candidate {
	root := cacheRoot()
	if root == "" || !strings.EqualFold(finalPath(root, true), root) {
		return nil
	}
	type cache struct {
		exe      string
		modified time.Time
	}
	var files []cache
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if e.IsDir() && cacheHash.MatchString(e.Name()) {
			exe := filepath.Join(root, e.Name(), "codex.exe")
			if stat, err := os.Stat(exe); err == nil {
				files = append(files, cache{exe, stat.ModTime()})
			}
		}
	}
	slices.SortFunc(files, func(a, b cache) int { return b.modified.Compare(a.modified) })
	var paths []candidate
	for _, c := range files {
		paths = append(paths, candidate{c.exe, "Codex Desktop 缓存"})
	}
	return append(paths, candidate{filepath.Join(root, "codex.exe"), "Codex Desktop 缓存"})
}

func fromPath() []candidate {
	cwd, _ := os.Getwd()
	var paths []candidate
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if !validPath(dir) || strings.EqualFold(cwd, dir) {
			continue
		}
		paths = append(paths, candidate{filepath.Join(dir, "codex.exe"), "PATH"}, candidate{filepath.Join(dir, "node_modules", "@openai", "codex", "bin", "codex.js"), "npm"})
	}
	return paths
}
