// Package store keeps desktop-only assistant state, separate from the LAN server.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/protection"
	"tongpin.local/lan/internal/desktop/wake"
	"tongpin.local/lan/internal/protocol"
)

type DB struct {
	sql *sql.DB
	old *binding.Store
}
type Slot struct {
	db      *DB
	account profile.Account
	id, key string
}
type settings struct {
	Record        binding.Record
	Legacy        *binding.Config
	LegacyPending bool `json:",omitempty"` // Read the warning saved by earlier V2 builds.
}

// Only opaque account and task keys, ordering and status are searchable.
// Message content, attachment bytes and settings stay in protected blobs.
const schema = `
CREATE TABLE IF NOT EXISTS Assistant(
 slot TEXT PRIMARY KEY, account TEXT NOT NULL, assistant TEXT NOT NULL,
 present INTEGER NOT NULL, paused INTEGER NOT NULL DEFAULT 0, payload BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS AssistantTask(
 slot TEXT NOT NULL, id TEXT NOT NULL, state TEXT NOT NULL, position INTEGER NOT NULL, payload BLOB,
 PRIMARY KEY(slot,id), FOREIGN KEY(slot) REFERENCES Assistant(slot) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS AssistantTaskInput(
 slot TEXT NOT NULL, task TEXT NOT NULL, n INTEGER NOT NULL, message TEXT NOT NULL, payload BLOB NOT NULL,
 PRIMARY KEY(slot,task,n), FOREIGN KEY(slot,task) REFERENCES AssistantTask(slot,id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS AssistantAttachment(
 slot TEXT NOT NULL, task TEXT NOT NULL, name TEXT NOT NULL, part INTEGER NOT NULL, payload BLOB NOT NULL,
 PRIMARY KEY(slot,task,name,part), FOREIGN KEY(slot) REFERENCES Assistant(slot) ON DELETE CASCADE);
PRAGMA user_version=1;`

func Open(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "assistant.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err == nil {
		if version > 1 {
			err = errors.New("助手数据库版本较新，请升级同频")
		} else {
			_, err = db.Exec(schema)
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db, binding.Open(dir)}, nil
}
func (db *DB) Close() error                            { return db.sql.Close() }
func (db *DB) Slot(a profile.Account, id string) *Slot { return &Slot{db, a, id, a.Key + "/" + id} }

func (s *Slot) valid(a profile.Account) bool {
	uid, err := client.MemberID(a.Secret)
	return err == nil && uid == a.MemberID && a.Key != "" && a.Key == s.account.Key && a.MemberID == s.account.MemberID && a.ServerID == s.account.ServerID && a.RoomID == s.account.RoomID && protocol.ValidAssistant(s.id)
}

func (db *DB) change(f func(*sql.Tx) error) error {
	tx, err := db.sql.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = f(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func seal(key string, value any) ([]byte, error) {
	raw, err := json.Marshal(struct {
		Key   string
		Value any
	}{key, value})
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	return protection.Seal(raw)
}
func open(key string, raw []byte, to any) error {
	data, err := protection.Open(raw)
	if err != nil {
		return err
	}
	defer clear(data)
	var v struct {
		Key   string
		Value json.RawMessage
	}
	if json.Unmarshal(data, &v) != nil || v.Key != key || json.Unmarshal(v.Value, to) != nil {
		return binding.ErrInvalid
	}
	return nil
}

// A tombstone in the original slot prevents abandoned pre-V2 records from
// reappearing after a deletion. Imported writer identities keep their old UID.
func (db *DB) Assistants(a profile.Account) ([]string, error) {
	original := db.Slot(a, "")
	if !original.valid(a) {
		return nil, binding.ErrInvalid
	}
	// A broken pre-V2 file must never hide later assistants. Migration and
	// discovery have separate failure domains; return the usable IDs and the warning.
	migrationErr := db.change(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM Assistant WHERE slot=?", original.key).Scan(&n); err != nil || n != 0 {
			return err
		}
		old, legacy, err := db.old.Export(a)
		if err != nil {
			return err
		}
		rec := settings{Record: binding.NewRecord(a), Legacy: legacy}
		if old != nil {
			rec.Record = *old
		}
		return original.write(tx, rec)
	})
	rows, err := db.sql.Query("SELECT assistant FROM Assistant WHERE account=? AND present=1 ORDER BY rowid", a.Key)
	if err != nil {
		return nil, errors.Join(migrationErr, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		if !protocol.ValidAssistant(id) {
			return nil, binding.ErrInvalid
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return ids, migrationErr
}

func (s *Slot) read(tx *sql.Tx) (settings, error) {
	var rec settings
	var data []byte
	err := tx.QueryRow("SELECT payload FROM Assistant WHERE slot=?", s.key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		rec.Record = binding.NewRecord(s.account)
		return rec, nil
	}
	if err != nil {
		return rec, err
	}
	if err = open(s.key, data, &rec); err != nil {
		return rec, err
	}
	rows, err := tx.Query("SELECT id,payload FROM AssistantTask WHERE slot=? AND state='running' ORDER BY position", s.key)
	if err != nil {
		return rec, err
	}
	var pending []binding.Pending
	for rows.Next() {
		var id string
		var p binding.Pending
		if err = rows.Scan(&id, &data); err != nil {
			rows.Close()
			return rec, err
		}
		if err = open(s.key+"/"+id, data, &p); err != nil {
			rows.Close()
			return rec, err
		}
		pending = append(pending, p)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return rec, err
	}
	for i, p := range pending {
		var messages []json.RawMessage
		key := "run/" + p.ClientID
		if p.Kind == "group" {
			key = "group/" + p.ClientID
		}
		entries, err := tx.Query("SELECT message,payload FROM AssistantTaskInput WHERE slot=? AND task=? ORDER BY n", s.key, key)
		if err != nil {
			return rec, err
		}
		for entries.Next() {
			var msg json.RawMessage
			var id string
			if err = entries.Scan(&id, &data); err == nil {
				err = open(s.key+"/"+key+"/"+id, data, &msg)
			}
			if err != nil {
				entries.Close()
				return rec, err
			}
			messages = append(messages, msg)
		}
		entries.Close()
		if err = entries.Err(); err != nil {
			return rec, err
		}
		pending[i].Messages, _ = json.Marshal(messages)
	}
	rec.Record.State.Pending = pending
	if cfg := rec.Record.State.Config; cfg != nil && cfg.ID != s.id {
		return rec, binding.ErrInvalid
	}
	return rec, rec.Record.Check(s.account)
}

func (s *Slot) write(tx *sql.Tx, rec settings) error {
	if err := rec.Record.Check(s.account); err != nil {
		return err
	}
	st := &rec.Record.State
	if st.Config != nil && st.Config.ID != s.id || st.Fork != nil && st.Fork.Config.ID != s.id {
		return binding.ErrInvalid
	}
	present := st.Config != nil || st.Fork != nil || rec.Legacy != nil
	pending := st.Pending
	st.Pending = nil
	data, err := seal(s.key, rec)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO Assistant(slot,account,assistant,present,payload) VALUES(?,?,?,?,?) ON CONFLICT(slot) DO UPDATE SET present=excluded.present,payload=excluded.payload", s.key, s.account.Key, s.id, present, data); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM AssistantTask WHERE slot=? AND state='running'", s.key); err != nil {
		return err
	}
	for i, p := range pending {
		key := "run/" + p.ClientID
		if p.Kind == "group" {
			key = "group/" + p.ClientID
		}
		var messages []json.RawMessage
		if json.Unmarshal(p.Messages, &messages) != nil {
			return binding.ErrInvalid
		}
		p.Messages = nil
		if err = s.saveTask(tx, key, "running", i, p); err != nil {
			return err
		}
		for n, m := range messages {
			var v struct{ ID string }
			if json.Unmarshal(m, &v) != nil || v.ID == "" {
				return binding.ErrInvalid
			}
			if err = s.input(tx, key, n, v.ID, m); err != nil {
				return err
			}
			if p.Kind != "group" {
				if _, err = tx.Exec("DELETE FROM AssistantTask WHERE slot=? AND id=? AND state='queued'", s.key, "queue/"+v.ID); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func (s *Slot) saveTask(tx *sql.Tx, key, state string, n int, v any) error {
	data, err := seal(s.key+"/"+key, v)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO AssistantTask(slot,id,state,position,payload) VALUES(?,?,?,?,?)", s.key, key, state, n, data)
	return err
}
func (s *Slot) input(tx *sql.Tx, key string, n int, id string, v any) error {
	data, err := seal(s.key+"/"+key+"/"+id, v)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO AssistantTaskInput(slot,task,n,message,payload) VALUES(?,?,?,?,?)", s.key, key, n, id, data)
	return err
}
func (s *Slot) load(a profile.Account) (settings, error) {
	if !s.valid(a) {
		return settings{}, binding.ErrInvalid
	}
	var v settings
	err := s.db.change(func(tx *sql.Tx) error { var e error; v, e = s.read(tx); return e })
	return v, err
}
func (s *Slot) Load(a profile.Account) (binding.State, error) {
	v, err := s.load(a)
	return v.Record.State, err
}
func (s *Slot) Legacy(a profile.Account) (*binding.Config, error) {
	v, err := s.load(a)
	if err == nil && v.Legacy != nil && v.LegacyPending && v.Legacy.LegacyReview == nil {
		v.Legacy.LegacyReview = &binding.LegacyReview{Thread: v.Legacy.Thread}
		if original, e := s.db.old.Legacy(a); e == nil && original != nil && original.Thread == v.Legacy.Thread && original.LegacyReview != nil {
			v.Legacy.LegacyReview = original.LegacyReview
		}
	}
	return v.Legacy, err
}
func (s *Slot) Save(a profile.Account, v binding.State) error {
	return s.SaveWithFiles(a, v, nil)
}

// The model must never receive a successful attach_file reply before the
// running job and the corresponding protected bytes are committed together.
func (s *Slot) SaveWithFiles(a profile.Account, v binding.State, files []wake.Blob) error {
	if !s.valid(a) || a.Left {
		return binding.ErrInvalid
	}
	return s.db.change(func(tx *sql.Tx) error {
		rec, err := s.read(tx)
		if err != nil {
			return err
		}
		if err = s.finish(tx, rec.Record.State.Pending, v.Pending); err != nil {
			return err
		}
		if err = rec.Record.Advance(v); err != nil {
			return err
		}
		if v.Fork == nil {
			rec.Legacy = nil
			rec.LegacyPending = false
		}
		if v.Config != nil && v.Config.Disabled {
			if err = s.clearTasks(tx); err != nil {
				return err
			}
		}
		if err = s.write(tx, rec); err != nil {
			return err
		}
		if err = s.put(tx, files); err != nil {
			return err
		}
		return s.sweep(tx)
	})
}
func (s *Slot) Abort(a profile.Account, id string) error {
	if !s.valid(a) {
		return binding.ErrInvalid
	}
	return s.db.change(func(tx *sql.Tx) error {
		rec, err := s.read(tx)
		if err != nil {
			return err
		}
		if err = rec.Record.Rollback(id); err != nil {
			return err
		}
		return s.write(tx, rec)
	})
}
func (s *Slot) clearTasks(tx *sql.Tx) error {
	for _, q := range []string{"DELETE FROM AssistantTask WHERE slot=?", "DELETE FROM AssistantAttachment WHERE slot=?", "UPDATE Assistant SET paused=0 WHERE slot=?"} {
		if _, err := tx.Exec(q, s.key); err != nil {
			return err
		}
	}
	return nil
}
func (s *Slot) Clear(a profile.Account) error {
	if !s.valid(a) {
		return binding.ErrInvalid
	}
	return s.db.change(func(tx *sql.Tx) error {
		rec, err := s.read(tx)
		if err != nil {
			return err
		}
		empty := binding.NewRecord(a)
		if c := rec.Record.State.Config; c != nil {
			empty.Revoked = c.Version
		}
		if f := rec.Record.State.Fork; f != nil {
			empty.Revoked = f.Config.Version
		}
		if err = s.clearTasks(tx); err != nil {
			return err
		}
		return s.write(tx, settings{Record: empty})
	})
}
