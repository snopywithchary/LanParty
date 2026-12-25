package binding

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"tongpin.local/lan/internal/desktop/profile"
)

// Record carries an upgrade checkpoint, including a suspended creation and
// its rollback data. Reuse the same transition checks for both stores.
type Record = document

func NewRecord(a profile.Account) Record { return Record{Format: formatVersion, Owner: owner(a)} }
func (d *document) Check(a profile.Account) error {
	if d.Format != formatVersion || d.Owner != owner(a) || d.State.validate() != nil {
		return ErrInvalid
	}
	return nil
}
func (d *document) Advance(state State) error {
	if (state.Config == nil && state.Fork == nil) || state.validate() != nil {
		return ErrInvalid
	}
	if err := d.change(state); err != nil {
		return err
	}
	if state.Fork != nil {
		if d.State.Fork == nil {
			d.RollbackPending = d.State.Pending
		}
		state.Config = d.State.Config
	} else {
		d.FirstIntent = false
		d.RollbackPending = nil
	}
	d.State = state
	return nil
}

func (d *document) Rollback(id string) error {
	f := d.State.Fork
	if f == nil || id != f.RequestID || f.Thread != "" {
		return ErrForkPending
	}
	d.State.Fork = nil
	d.State.Pending = d.RollbackPending
	d.FirstIntent = false
	d.RollbackPending = nil
	return nil
}

// Export takes a verified copy before the first migration. The source file
// remains untouched. Empty records (revocations) also prevent legacy fallback.
func (s *Store) Export(a profile.Account) (*Record, *Config, error) {
	s.mu.Lock()
	doc, err := s.read(a)
	s.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	var legacy *Config
	if doc == nil {
		legacy, err = s.Legacy(a)
		if err != nil || legacy == nil {
			return nil, nil, err
		}
	}
	dir, err := s.folder(a)
	if err != nil {
		return nil, nil, err
	}
	src := filepath.Join(dir, filename)
	if legacy != nil {
		src = s.legacyPath(a, dir)
	}
	if err = backup(src); err != nil {
		return nil, nil, err
	}
	return doc, legacy, nil
}
func backup(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	out, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.pre-v2")
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, file); err == nil {
		err = out.Sync()
	}
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		return errors.New("旧助手记录备份失败，已保留原文件")
	}
	return nil
}
