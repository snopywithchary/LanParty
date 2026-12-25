package task

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Check every file before upload. The invoking CLI alone can open a path.
// A group, a browser and the listening desktop never receive these paths.
func ReadSelected(ctx context.Context, home string, paths []string) ([]Attachment, error) {
	if len(paths) > maxFiles {
		return nil, errors.New("每条消息最多 6 个附件。")
	}
	private, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, errors.New("无法核对同频用户数据目录。")
	}
	remaining := int64(maxBytes)
	var files []Attachment
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := selected(path, private, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(f.Data))
		files = append(files, f)
	}
	return files, nil
}

var invalidSelected = errors.New("附件不存在、已更改或不是本机普通文件，不支持目录、链接或设备。")

func selected(path, private string, remaining int64) (Attachment, error) {
	var empty Attachment
	abs, err := filepath.Abs(path)
	if err != nil || !localFile(abs) {
		return empty, invalidSelected
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return empty, invalidSelected
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil || !strings.EqualFold(abs, real) {
		return empty, invalidSelected
	}
	if rel, err := filepath.Rel(private, real); err == nil && filepath.IsLocal(rel) {
		return empty, errors.New("不能发送同频用户数据目录中的文件。")
	}
	if info.Size() > remaining {
		return empty, errors.New("附件合计不能超过 50 MiB。")
	}
	f, err := os.Open(abs)
	if err != nil {
		return empty, invalidSelected
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !same(info, before) || !singleLink(f) || !originalPath(f, real) {
		return empty, invalidSelected
	}
	data, err := readSnapshot(f, info)
	if err != nil {
		return empty, invalidSelected
	}
	current, err := os.Lstat(abs)
	if err != nil || !same(info, current) || !originalPath(f, real) {
		return empty, invalidSelected
	}
	return Attachment{Name: filepath.Base(real), Data: data}, nil
}

func localFile(path string) bool {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' || !filepath.IsLocal(strings.TrimPrefix(path[2:], "\\")) || strings.Contains(path[2:], ":") {
		return false
	}
	drive, err := windows.UTF16PtrFromString(volume + "\\")
	return err == nil && windows.GetDriveType(drive) != windows.DRIVE_REMOTE
}

// Check the final path by handle too. Short names, directory junctions
// and changed ancestors must not defeat the private directory exclusion.
func originalPath(f *os.File, path string) bool {
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		return false
	}
	return strings.EqualFold(strings.TrimPrefix(windows.UTF16ToString(buf[:n]), "\\\\?\\"), path)
}
