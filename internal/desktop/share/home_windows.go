package share

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func homes() []string {
	if dir := os.Getenv("TONGPIN_HOME"); dir != "" {
		return []string{dir}
	}
	var result []string
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		result = append(result, filepath.Join(dir, "TongpinData"))
	}
	// The Codex workspace sandbox may remap LOCALAPPDATA only.
	if dir, err := os.UserHomeDir(); err == nil && dir != "" {
		result = append(result, filepath.Join(dir, "AppData", "Local", "TongpinData"))
	}
	if dir, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0); err == nil && dir != "" {
		result = append(result, filepath.Join(dir, "TongpinData"))
	}
	return result
}
