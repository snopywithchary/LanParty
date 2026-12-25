package binding

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/protection"
)

const (
	formatVersion = 1
	filename      = "assistant.dat"
	maxBytes      = 16 << 20
)

var errRead = errors.New("无法读取此群的助手绑定，请核对本机账户和原存档")

type Store struct {
	dir string
	mu  sync.Mutex
}

func Open(dir string) *Store { return &Store{dir: dir} }

// Include the owner and server inside the authenticated record, so a file
// copied into another account's directory cannot confer any permissions.
type identity struct{ Key, ServerID, RoomID, MemberID string }
type document struct {
	Format          int
	Owner           identity
	Revoked         string
	FirstIntent     bool
	RollbackPending []Pending `json:",omitempty"`
	State           State
}

func owner(a profile.Account) identity {
	return identity{a.Key, a.ServerID, a.RoomID, a.MemberID}
}

func (s *Store) folder(a profile.Account) (string, error) {
	uid, err := client.MemberID(a.Secret)
	if err != nil || uid != a.MemberID || !filepath.IsLocal(a.Key) || !keyPattern.MatchString(a.Key) ||
		!keyPattern.MatchString(a.ServerID) || len(a.RoomID) != 10 {
		return "", ErrInvalid
	}
	for _, c := range a.RoomID {
		if c < '0' || c > '9' {
			return "", ErrInvalid
		}
	}
	return filepath.Join(s.dir, "groups", a.Key), nil
}

func readProtected(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	sealed, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(sealed) > maxBytes {
		return nil, errRead
	}
	data, err := protection.Open(sealed)
	if err != nil {
		return nil, errRead
	}
	return data, nil
}

func (s *Store) read(a profile.Account) (*document, error) {
	dir, err := s.folder(a)
	if err != nil {
		return nil, err
	}
	raw, err := readProtected(filepath.Join(dir, filename))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errRead
	}
	defer clear(raw)
	var doc document
	if json.Unmarshal(raw, &doc) != nil || doc.Format != formatVersion || doc.Owner != owner(a) || doc.State.validate() != nil {
		return nil, errRead
	}
	if len(doc.RollbackPending) > 0 {
		previous := State{Config: doc.State.Config, Pending: doc.RollbackPending}
		if doc.FirstIntent || doc.State.Fork == nil || previous.validate() != nil {
			return nil, errRead
		}
	}
	return &doc, nil
}

func (s *Store) Load(a profile.Account) (State, error) {
	if a.Left {
		return State{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read(a)
	if err != nil || doc == nil {
		return State{}, err
	}
	return doc.State, nil
}

// Save commits a remembered setting, a thread/start intent or a pending task.
// A persisted intent cannot be started twice.
func (s *Store) Save(a profile.Account, state State) error {
	if a.Left || (state.Config == nil && state.Fork == nil) || state.validate() != nil {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read(a)
	if err != nil {
		return err
	}
	if doc == nil {
		doc = &document{Format: formatVersion, Owner: owner(a), FirstIntent: state.Fork != nil}
	}
	if err = doc.Advance(state); err != nil {
		return err
	}
	return s.write(a, doc)
}

func (d *document) change(next State) error {
	if f := d.State.Fork; f != nil {
		if n := next.Fork; n != nil {
			if f.Thread != "" || n.Thread == "" || n.RequestID != f.RequestID || n.Source != f.Source || n.Config.Version != f.Config.Version {
				return ErrForkPending
			}
		} else if next.Config.Version != f.Config.Version || next.Config.Thread == f.Source ||
			(f.Thread != "" && next.Config.Thread != f.Thread) {
			return ErrForkPending
		}
	}
	if next.Fork != nil && next.Fork.Config.Version == d.Revoked ||
		next.Config != nil && next.Config.Version == d.Revoked {
		return ErrInvalid
	}
	if len(next.Pending) > 0 && (d.State.Config == nil || d.State.Config.Version != next.Config.Version ||
		d.State.Config.Thread != next.Config.Thread) {
		return ErrInvalid
	}
	for _, p := range next.Pending {
		for _, prev := range d.State.Pending {
			if p.RequestID != prev.RequestID && p.ClientID != prev.ClientID {
				continue
			}
			if p.RequestID != prev.RequestID || p.ClientID != prev.ClientID || p.Kind != prev.Kind ||
				prev.TurnID != "" && p.TurnID != prev.TurnID ||
				prev.OutputFailed && !p.OutputFailed ||
				prev.Ready && (!p.Ready || prev.Answer != p.Answer || len(prev.Outputs) != len(p.Outputs)) ||
				len(prev.Outputs) > len(p.Outputs) ||
				!slices.EqualFunc(prev.Outputs, p.Outputs[:len(prev.Outputs)], func(a, b Output) bool { return a.Name == b.Name && a.Size == b.Size }) ||
				prev.Attempted && (!p.Attempted || !slices.Equal(prev.Files, p.Files)) {
				return ErrInvalid
			}
		}
	}
	return nil
}

// Abort is only for a definite failure before issuing thread/start.
// A timeout or failed result write must leave the intent intact.
func (s *Store) Abort(a profile.Account, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read(a)
	if err != nil {
		return err
	}
	if doc == nil || doc.State.Fork == nil || doc.State.Fork.RequestID != requestID || doc.State.Fork.Thread != "" {
		return ErrForkPending
	}
	if doc.FirstIntent {
		// Only undo a newly created record. Never remove an older revocation.
		dir, err := s.folder(a)
		if err != nil {
			return err
		}
		return os.Remove(filepath.Join(dir, filename))
	}
	doc.State.Fork = nil
	doc.State.Pending = doc.RollbackPending
	doc.RollbackPending = nil
	return s.write(a, doc)
}

// Clear leaves a protected tombstone, never a fallback to codex-resume.dat.
// An explicit leave can clear an account after its profile has been marked left.
func (s *Store) Clear(a profile.Account) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read(a)
	if errors.Is(err, errRead) {
		dir, err := s.folder(a)
		if err != nil {
			return err
		}
		if err := preserveUnreadable(dir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if doc == nil {
		doc = &document{Format: formatVersion, Owner: owner(a)}
	}
	if doc.State.Config != nil {
		doc.Revoked = doc.State.Config.Version
	}
	if doc.State.Fork != nil {
		doc.Revoked = doc.State.Fork.Config.Version
	}
	doc.State = State{}
	doc.FirstIntent = false
	doc.RollbackPending = nil
	return s.write(a, doc)
}

// Only an explicit Clear may replace an unreadable binding. Preserve the exact
// bytes in a sibling file first. Load and Legacy never look for backups.
func preserveUnreadable(dir string) error {
	path := filepath.Join(dir, filename)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errRead
	}
	src, err := os.Open(path)
	if err != nil {
		return errRead
	}
	defer src.Close()
	backup, err := os.CreateTemp(dir, filename+".*.unreadable")
	if err != nil {
		return err
	}
	if _, err = io.CopyN(backup, src, info.Size()); err == nil {
		err = backup.Sync()
	}
	closeErr := backup.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(backup.Name())
		return errRead
	}
	return nil
}

func (s *Store) write(a profile.Account, doc *document) error {
	dir, err := s.folder(a)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return ErrInvalid
	}
	defer clear(raw)
	sealed, err := protection.Seal(raw)
	if err != nil {
		return errors.New("无法使用当前 Windows 账户保护助手绑定")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filename+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(sealed)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	check, err := readProtected(tmp)
	defer clear(check)
	if err != nil || !bytes.Equal(check, raw) {
		return errors.New("助手存档校验失败，已保留原记录")
	}
	return os.Rename(tmp, filepath.Join(dir, filename))
}
