// Package data owns the server's local data directory and persistent key.
package data

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const (
	keyName     = "server.key"
	lockName    = "server.lock"
	keySize     = 32
	maxEnvelope = 64 << 10
)

var ErrInUse = errors.New("该数据目录已有服务正在运行")

// Directory must outlive the store. Close the store before releasing its directory.
type Directory struct {
	Key  []byte
	lock io.Closer
	once sync.Once
	err  error
}

func (d *Directory) Close() error {
	d.once.Do(func() {
		clear(d.Key)
		d.err = d.lock.Close()
	})
	return d.err
}

func Open(dir string) (*Directory, error) {
	if dir == "" {
		return nil, errors.New("未指定数据目录")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("数据目录不能是链接或普通文件")
	}
	// Refuse an old client/server directory without even creating a lock in it.
	if _, err = inspect(root); err != nil {
		return nil, err
	}
	lock, err := acquire(filepath.Join(root, lockName))
	if err != nil {
		return nil, err
	}
	// Another initializer may have completed between inspection and acquisition.
	key, err := loadKey(root)
	if err != nil {
		lock.Close()
		return nil, err
	}
	return &Directory{Key: key, lock: lock}, nil
}

func inspect(root string) (bool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	var hasKey, hasDB, hasSidecar, hasFilesDir bool
	for _, e := range entries {
		if e.Name() == "files" && e.IsDir() {
			hasFilesDir = true
			continue
		}
		if !e.Type().IsRegular() {
			return false, errors.New("数据目录中存在无效的文件类型")
		}
		switch e.Name() {
		case lockName:
		case keyName:
			hasKey = true
		case "tongpin.db":
			hasDB = true
		case "tongpin.db-wal", "tongpin.db-shm", "tongpin.db-journal":
			hasSidecar = true
		default:
			return false, errors.New("请选择空目录或现有的同频 Go 服务端数据目录")
		}
	}
	if !hasDB {
		// Initialization may stop after creating the key and empty files/
		// directory. Any object or SQLite sidecar means this is not a fresh store.
		if hasFilesDir && !hasSidecar {
			files, err := os.Open(filepath.Join(root, "files"))
			if err != nil {
				return false, err
			}
			defer files.Close()
			_, err = files.Readdirnames(1)
			if err == io.EOF {
				return hasKey, nil
			}
			if err != nil {
				return false, err
			}
		}
		if hasSidecar || hasFilesDir {
			return false, errors.New("检测到已有附件或数据库日志，但缺少 tongpin.db，请先从备份恢复")
		}
	} else if !hasKey {
		return false, errors.New("已有数据缺少服务端密钥，请从备份恢复")
	}
	return hasKey, nil
}

func loadKey(root string) ([]byte, error) {
	exists, err := inspect(root)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, keyName)
	if exists {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		blob, err := io.ReadAll(io.LimitReader(file, maxEnvelope+1))
		if err != nil {
			return nil, err
		}
		if len(blob) == 0 || len(blob) > maxEnvelope {
			return nil, errors.New("服务端密钥文件大小无效")
		}
		key, err := unprotect(blob)
		if err != nil {
			return nil, fmt.Errorf("当前用户无法读取服务端密钥，请核对运行账户和备份: %w", err)
		}
		if len(key) != keySize {
			clear(key)
			return nil, errors.New("服务端密钥长度无效")
		}
		return key, nil
	}
	key := make([]byte, keySize)
	rand.Read(key)
	blob, err := protect(key)
	if err != nil {
		clear(key)
		return nil, fmt.Errorf("无法保护服务端密钥: %w", err)
	}
	// Never overwrite an existing key, including after a failed or partial write.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		clear(key)
		return nil, err
	}
	if _, err = f.Write(blob); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		clear(key)
		return nil, err
	}
	return key, nil
}
