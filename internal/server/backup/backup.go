// Package backup creates and verifies offline, current-user server backups.
// A backup is never opened as a live database. All restores start in a private
// sibling of a new destination; publication is a single no-replace move.
package backup

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	sqlitedriver "modernc.org/sqlite"

	"tongpin.local/lan/internal/server/data"
	"tongpin.local/lan/internal/server/store"
)

const (
	database = "tongpin.db"
	envelope = "server.key"
	manifest = "manifest.json"
)

type report = store.AuditReport

func Create(ctx context.Context, source, target string) (report, error) {
	if strings.TrimSpace(target) == "" {
		return report{}, errors.New("缺少备份目标目录")
	}
	return Stage(ctx, source, target, inspect(true))
}

// Check audits an offline server using a temporary snapshot, never upgrading its DB.
func Check(ctx context.Context, source string) (report, error) {
	return Stage(ctx, source, "", inspect(false))
}

func Restore(ctx context.Context, source, target string) (report, error) {
	if strings.TrimSpace(target) == "" {
		return report{}, errors.New("缺少恢复目标目录")
	}
	return Stage(ctx, source, target, restore)
}

func Verify(ctx context.Context, backupPath string) (report, error) {
	return Stage(ctx, backupPath, "", restore)
}

// Stage passes the absolute source and a fresh directory with an empty files/
// to build. The caller must validate the result and close its handles before
// returning. Only a successful, uncancelled operation publishes the directory.
// An empty target means inspect only; the temporary copy is always discarded.
func Stage(ctx context.Context, source, target string, build func(context.Context, string, string) (store.AuditReport, error)) (store.AuditReport, error) {
	if err := ctx.Err(); err != nil {
		return report{}, err
	}
	src, dst, stage, err := stagePaths(source, target)
	if err != nil {
		return report{}, err
	}
	defer func() {
		if stage != "" {
			_ = os.RemoveAll(stage)
		}
	}()
	if err = os.Mkdir(filepath.Join(stage, "files"), 0700); err != nil {
		return report{}, err
	}
	r, err := build(ctx, src, stage)
	if err != nil {
		return report{}, err
	}
	if err = ctx.Err(); err != nil {
		return report{}, err
	}
	if dst != "" {
		if err = publish(stage, dst); err != nil {
			return report{}, err
		}
		stage = ""
	}
	return r, nil
}

// With the server stopped and locked, let SQLite recover a disposable copy.
// Opening even a read-only WAL database can create sidecars beside the input.
// Neither journal recovery nor schema upgrades should affect the original.
func snapshot(ctx context.Context, src, dst string) (err error) {
	work, err := os.MkdirTemp(filepath.Dir(dst), ".sqlite-")
	if err != nil {
		return err
	}
	// A cleanup failure must never publish the raw working copy with the backup.
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	local := filepath.Join(work, database)
	for _, suffix := range []string{"", "-wal", "-journal"} {
		if _, err := os.Lstat(src + suffix); suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := transfer(ctx, src+suffix, local+suffix); err != nil {
			return err
		}
	}
	db, err := gorm.Open(sqlite.Dialector{DriverName: "sqlite", DSN: local}, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return fmt.Errorf("打开临时数据库失败: %w", err)
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	db = db.WithContext(ctx)
	if !db.Migrator().HasTable("schema_versions") {
		return errors.New("源数据库不是可识别的同频服务端数据库")
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driver any) error {
		source, ok := driver.(interface {
			NewBackup(string) (*sqlitedriver.Backup, error)
		})
		if !ok {
			return errors.New("当前 SQLite 驱动不支持一致快照")
		}
		job, err := source.NewBackup(dst)
		if err != nil {
			return err
		}
		for more := true; more && err == nil; {
			if err = ctx.Err(); err != nil {
				break
			}
			more, err = job.Step(256)
		}
		return errors.Join(err, job.Finish())
	})
}

func inspect(backup bool) func(context.Context, string, string) (report, error) {
	return func(ctx context.Context, src, stage string) (report, error) {
		// Do not let data.Open initialize a directory selected in error.
		for _, name := range []string{database, envelope} {
			f, err := regular(filepath.Join(src, name))
			if err != nil {
				return report{}, err
			}
			f.Close()
		}
		lock, err := data.Open(src)
		if err != nil {
			return report{}, err
		}
		defer lock.Close()
		files := filepath.Join(src, "files")
		if _, err = directory(files, nil); err != nil {
			return report{}, err
		}
		if err = snapshot(ctx, filepath.Join(src, database), filepath.Join(stage, database)); err != nil {
			return report{}, fmt.Errorf("生成 SQLite 快照失败: %w", err)
		}
		r, err := audit(ctx, stage, lock.Key, files)
		if err != nil || !backup {
			return r, err
		}
		if err = transfer(ctx, filepath.Join(src, envelope), filepath.Join(stage, envelope)); err != nil {
			return report{}, err
		}
		for _, id := range r.Objects {
			if !objectName.MatchString(id) {
				return report{}, errors.New("附件存储标识无效")
			}
			if err = transfer(ctx, filepath.Join(files, id), filepath.Join(stage, "files", id)); err != nil {
				return report{}, err
			}
		}
		r, err = audit(ctx, stage, lock.Key, filepath.Join(stage, "files"))
		if err != nil {
			return report{}, err
		}
		seal, err := inventory(ctx, stage, r.Objects, lock.Key)
		if err != nil {
			return report{}, err
		}
		out, err := os.OpenFile(filepath.Join(stage, manifest), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return report{}, err
		}
		if _, err = out.Write(seal); err == nil {
			err = out.Sync()
		}
		return r, errors.Join(err, out.Close())
	}
}

func audit(ctx context.Context, stage string, key []byte, files string) (report, error) {
	db, err := store.OpenSnapshot(stage, key)
	if err != nil {
		return report{}, fmt.Errorf("打开快照失败: %w", err)
	}
	r, err := db.AuditFiles(ctx, files)
	return r, errors.Join(err, db.Close())
}

// Derive a dedicated manifest key. Only encrypted files and opaque object names
// appear in the manifest. Rebuild it from the actual directory, never use paths
// supplied by an untrusted manifest to open files.
func inventory(ctx context.Context, root string, objects []string, key []byte) ([]byte, error) {
	checksums := make(map[string]string, len(objects)+2)
	names := []string{database, envelope}
	for _, id := range objects {
		names = append(names, "files/"+id)
	}
	for _, name := range names {
		f, err := regular(filepath.Join(root, name))
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		err = stream(ctx, h, f)
		f.Close()
		if err != nil {
			return nil, err
		}
		checksums[name] = hex.EncodeToString(h.Sum(nil))
	}
	raw, err := json.Marshal(checksums)
	if err != nil {
		return nil, err
	}
	secret, err := hkdf.Key(sha256.New, key, nil, "tongpin/backup/v1", 32)
	if err != nil {
		return nil, err
	}
	defer clear(secret)
	mac := hmac.New(sha256.New, secret)
	mac.Write(raw)
	return json.Marshal(map[string]any{"version": 1, "files": checksums, "hmac": hex.EncodeToString(mac.Sum(nil))})
}

func restore(ctx context.Context, src, stage string) (report, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return report{}, err
	}
	if len(entries) != 4 {
		return report{}, errors.New("备份目录存在缺失或额外文件")
	}
	files := filepath.Join(src, "files")
	if _, err = directory(files, nil); err != nil {
		return report{}, err
	}
	entries, err = os.ReadDir(files)
	if err != nil {
		return report{}, err
	}
	var objects []string
	names := []string{database, envelope}
	for _, e := range entries {
		if !objectName.MatchString(e.Name()) {
			return report{}, errors.New("备份附件标识无效")
		}
		objects = append(objects, e.Name())
		names = append(names, "files/"+e.Name())
	}
	for _, name := range names {
		if err = transfer(ctx, filepath.Join(src, name), filepath.Join(stage, name)); err != nil {
			return report{}, err
		}
	}
	lock, err := data.Open(stage)
	if err != nil {
		return report{}, err
	}
	defer lock.Close()
	seal, err := inventory(ctx, stage, objects, lock.Key)
	if err != nil {
		return report{}, err
	}
	file, err := regular(filepath.Join(src, manifest))
	if err != nil {
		return report{}, err
	}
	hash := sha256.New()
	err = stream(ctx, hash, file)
	file.Close()
	if err != nil {
		return report{}, err
	}
	expected := sha256.Sum256(seal)
	if !hmac.Equal(expected[:], hash.Sum(nil)) {
		return report{}, errors.New("备份清单或文件校验失败")
	}
	r, err := audit(ctx, stage, lock.Key, filepath.Join(stage, "files"))
	if err != nil {
		return report{}, err
	}
	if !slices.Equal(objects, r.Objects) {
		return report{}, errors.New("备份附件和消息引用不一致")
	}
	return r, nil
}
