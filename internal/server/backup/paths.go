package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var objectName = regexp.MustCompile(`^[A-Z2-7]{26,64}$`)

const pendingPrefix = ".tongpin-pending-"

// IsPending identifies unpublished data left behind if an offline operation
// is interrupted. An active server must never start in one of these paths.
func IsPending(path string) bool {
	path, err := filepath.Abs(path)
	if err != nil {
		return true
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	for {
		if strings.HasPrefix(strings.ToLower(filepath.Base(path)), pendingPrefix) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// Require real directories all the way to the root, including staging parents.
// SameFile also catches alternate spellings of an ancestor (e.g. Windows 8.3).
func directory(path string, outside os.FileInfo) (os.FileInfo, error) {
	var first os.FileInfo
	for {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || reparsePoint(info) {
			return nil, errors.New("备份路径不能包含链接或重定向目录")
		}
		if outside != nil && os.SameFile(info, outside) {
			return nil, errors.New("目标目录不能位于源目录内")
		}
		if first == nil {
			first = info
		}
		parent := filepath.Dir(path)
		if path == parent {
			return first, nil
		}
		path = parent
	}
}

func regular(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || reparsePoint(info) {
		return nil, errors.New("备份文件不能为链接或特殊文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !singleLink(f) {
		f.Close()
		return nil, errors.New("备份文件被替换或存在硬链接")
	}
	return f, nil
}

func stagePaths(source, target string) (string, string, string, error) {
	if strings.TrimSpace(source) == "" {
		return "", "", "", errors.New("缺少源目录")
	}
	if IsPending(source) || (target != "" && IsPending(target)) {
		return "", "", "", errors.New("不能使用尚未完成的临时数据目录")
	}
	src, err := filepath.Abs(source)
	if err != nil {
		return "", "", "", err
	}
	origin, err := directory(src, nil)
	if err != nil {
		return "", "", "", err
	}
	var parent string
	if target != "" {
		target, err = filepath.Abs(target)
		if err != nil {
			return "", "", "", err
		}
		if _, err = os.Lstat(target); err == nil {
			return "", "", "", os.ErrExist
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", "", err
		}
		parent = filepath.Dir(target)
	} else {
		parent, err = filepath.EvalSymlinks(os.TempDir())
		if err != nil {
			return "", "", "", err
		}
	}
	if _, err = directory(parent, origin); err != nil {
		return "", "", "", err
	}
	stage, err := os.MkdirTemp(parent, pendingPrefix)
	return src, target, stage, err
}

func transfer(ctx context.Context, src, dst string) error {
	in, err := regular(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err = stream(ctx, out, in); err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

func stream(ctx context.Context, out io.Writer, in *os.File) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := io.CopyN(out, in, 1<<20)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
