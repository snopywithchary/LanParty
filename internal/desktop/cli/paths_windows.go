package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

var (
	drivePath  = regexp.MustCompile(`(?i)^[a-z]:\\[^:\x00-\x1f"<>|?*]*$`)
	storeRoot  = regexp.MustCompile(`(?i)^[a-z]:\\(?:Program Files\\)?WindowsApps\\OpenAI\.Codex_(\d+\.\d+\.\d+\.\d+)_(?:x64|arm64|x86|neutral)__2p2nqsd0c76g0$`)
	desktopApp = regexp.MustCompile(`(?i)\\OpenAI\.Codex_[^\\]+\\app\\codex\.exe$`)
)

func validPath(path string) bool {
	if !drivePath.MatchString(path) || filepath.Clean(path) != path || len(path) > 3 && !filepath.IsLocal(path[3:]) {
		return false
	}
	for _, part := range strings.Split(path[3:], `\`) {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}

func finalPath(path string, dir bool) string {
	if !validPath(path) {
		return ""
	}
	drive, _ := windows.UTF16PtrFromString(path[:3])
	if windows.GetDriveType(drive) == windows.DRIVE_REMOTE {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || dir && !stat.IsDir() || !dir && !stat.Mode().IsRegular() {
		return ""
	}
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
	if err != nil || n >= uint32(len(buf)) {
		return ""
	}
	real := strings.TrimPrefix(windows.UTF16ToString(buf[:n]), `\\?\`)
	if !validPath(real) {
		return ""
	}
	return real
}

func packageOf(exe string) string {
	root := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	if !storeRoot.MatchString(root) || !strings.EqualFold(filepath.Join(root, "app", "resources", "codex.exe"), exe) {
		return ""
	}
	return filepath.Base(root)
}

// Store packages may move between WindowsApps volumes, but neither package
// identity nor the executable relative to the package may change.
func sameStorePackage(path, real string) bool {
	pkg := packageOf(path)
	return pkg != "" && strings.EqualFold(pkg, packageOf(real))
}

func safeExecutable(path string) string {
	if !strings.EqualFold(filepath.Base(path), "codex.exe") || desktopApp.MatchString(path) {
		return ""
	}
	real := finalPath(path, false)
	if !strings.EqualFold(real, path) && !sameStorePackage(path, real) {
		return ""
	}
	return real
}

// npm's JS launcher selects a native executable. Validate its manifest and
// follow only the known Windows layouts, without running node or a .cmd shim.
func npmExecutables(entry string) []string {
	if !strings.HasSuffix(strings.ToLower(entry), `\node_modules\@openai\codex\bin\codex.js`) || !strings.EqualFold(finalPath(entry, false), entry) {
		return nil
	}
	root := filepath.Dir(filepath.Dir(entry))
	manifest := filepath.Join(root, "package.json")
	if !strings.EqualFold(finalPath(manifest, false), manifest) {
		return nil
	}
	f, err := os.Open(manifest)
	if err != nil {
		return nil
	}
	defer f.Close()
	var pkg struct {
		Name string
		Bin  map[string]string
	}
	if json.NewDecoder(io.LimitReader(f, 65536)).Decode(&pkg) != nil || pkg.Name != "@openai/codex" || strings.TrimPrefix(pkg.Bin["codex"], "./") != "bin/codex.js" {
		return nil
	}
	arch, triple := "x64", "x86_64-pc-windows-msvc"
	if runtime.GOARCH == "arm64" {
		arch, triple = "arm64", "aarch64-pc-windows-msvc"
	} else if runtime.GOARCH != "amd64" {
		return nil
	}
	vendor := filepath.Join("vendor", triple, "codex", "codex.exe")
	platform := "codex-win32-" + arch
	return []string{
		filepath.Join(root, "node_modules", "@openai", platform, vendor),
		filepath.Join(filepath.Dir(root), platform, vendor),
		filepath.Join(root, vendor),
		filepath.Join(filepath.Dir(root), platform, "vendor", triple, "bin", "codex.exe"),
		filepath.Join(root, "node_modules", "@openai", platform, "vendor", triple, "bin", "codex.exe"),
	}
}
