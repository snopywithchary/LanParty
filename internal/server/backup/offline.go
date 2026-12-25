package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"tongpin.local/lan/internal/server/data"
	"tongpin.local/lan/internal/server/store"
)

// Offline holds the existing directory lock from the first audit through
// shutdown. Read-only commands inspect a recovered copy, never a live DB.
func Offline(ctx context.Context, source string, write bool, action func(*store.Store, store.AuditReport) error) (store.AuditReport, error) {
	return Stage(ctx, source, "", func(ctx context.Context, src, stage string) (r report, err error) {
		for _, name := range []string{database, envelope, database + "-wal", database + "-shm", database + "-journal"} {
			f, e := regular(filepath.Join(src, name))
			if name != database && name != envelope && errors.Is(e, os.ErrNotExist) {
				continue
			}
			if e != nil {
				return report{}, e
			}
			f.Close()
		}
		lock, err := data.Open(src)
		if err != nil {
			return report{}, err
		}
		defer func() { err = errors.Join(err, lock.Close()) }()
		files := filepath.Join(src, "files")
		if _, err = directory(files, nil); err != nil {
			return report{}, err
		}
		// store.Open also initializes new databases. Require a recognizable
		// schema on a disposable copy before allowing it to open the source.
		if err = snapshot(ctx, filepath.Join(src, database), filepath.Join(stage, database)); err != nil {
			return report{}, err
		}
		var db *store.Store
		if write {
			db, err = store.Open(src, lock.Key)
		} else {
			db, err = store.OpenSnapshot(stage, lock.Key)
		}
		if err != nil {
			return report{}, err
		}
		defer func() { err = errors.Join(err, db.Close()) }()
		r, err = db.AuditFiles(ctx, files)
		if err != nil {
			return report{}, err
		}
		if err = action(db, r); err != nil {
			return report{}, err
		}
		if write {
			return db.Audit(ctx)
		}
		return r, nil
	})
}
