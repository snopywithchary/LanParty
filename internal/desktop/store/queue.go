package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/wake"
)

func (s *Slot) LoadQueue() ([]wake.Message, bool, error) {
	var messages []wake.Message
	var paused bool
	err := s.db.change(func(tx *sql.Tx) error {
		var err error
		if !s.valid(s.account) {
			return binding.ErrInvalid
		}
		if err = tx.QueryRow("SELECT paused FROM Assistant WHERE slot=?", s.key).Scan(&paused); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT i.task, i.message, i.payload FROM AssistantTask AS t JOIN AssistantTaskInput AS i
    ON t.slot=i.slot AND t.id=i.task WHERE t.slot=? AND t.state='queued' ORDER BY t.position`, s.key)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key, id string
			var raw []byte
			var m wake.Message
			if err = rows.Scan(&key, &id, &raw); err != nil {
				return err
			}
			if err = open(s.key+"/"+key+"/"+id, raw, &m); err != nil {
				return err
			}
			if m.ID != id || key != "queue/"+id {
				return binding.ErrInvalid
			}
			messages = append(messages, m)
		}
		return rows.Err()
	})
	return messages, paused, err
}

// The queue may save while a turn is being acknowledged. Never put a
// dispatched or finished input back on the queue from a stale snapshot.
func (s *Slot) SaveQueue(messages []wake.Message, paused bool, files []wake.Blob) error {
	if !s.valid(s.account) || s.account.Left {
		return binding.ErrInvalid
	}
	return s.db.change(func(tx *sql.Tx) error {
		var err error
		result, err := tx.Exec("UPDATE Assistant SET paused=? WHERE slot=? AND present=1", paused, s.key)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return binding.ErrInvalid
		}
		if _, err = tx.Exec("DELETE FROM AssistantTask WHERE slot=? AND state='queued'", s.key); err != nil {
			return err
		}
		for n, m := range messages {
			if m.ID == "" {
				return binding.ErrInvalid
			}
			var skip bool
			if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM AssistantTask WHERE slot=? AND id=?) OR
     EXISTS(SELECT 1 FROM AssistantTaskInput WHERE slot=? AND message=? AND task LIKE 'run/%')`,
				s.key, "done/"+m.ID, s.key, m.ID).Scan(&skip); err != nil {
				return err
			}
			if skip {
				continue
			}
			key := "queue/" + m.ID
			if _, err = tx.Exec("INSERT INTO AssistantTask(slot,id,state,position) VALUES(?,?,'queued',?)", s.key, key, n); err != nil {
				return err
			}
			if err = s.input(tx, key, 0, m.ID, m); err != nil {
				return err
			}
		}
		if err = s.put(tx, files); err != nil {
			return err
		}
		return s.sweep(tx)
	})
}

func (s *Slot) Handled(id string) (bool, error) {
	var found bool
	err := s.db.sql.QueryRow("SELECT EXISTS(SELECT 1 FROM AssistantTask WHERE slot=? AND id=?)", s.key, "done/"+id).Scan(&found)
	return found, err
}
func (s *Slot) finish(tx *sql.Tx, prev, next []binding.Pending) error {
	for _, p := range prev {
		if p.Kind == "group" || slices.ContainsFunc(next, func(n binding.Pending) bool { return n.ClientID == p.ClientID }) {
			continue
		}
		var msgs []struct{ ID string }
		if err := json.Unmarshal(p.Messages, &msgs); err != nil {
			return err
		}
		for _, m := range msgs {
			if _, err := tx.Exec("INSERT OR IGNORE INTO AssistantTask(slot,id,state,position) VALUES(?,?,'done',0)", s.key, "done/"+m.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *Slot) sweep(tx *sql.Tx) error {
	_, err := tx.Exec(`DELETE FROM AssistantAttachment WHERE slot=? AND task NOT IN
    (SELECT message FROM AssistantTaskInput WHERE slot=?)`, s.key, s.key)
	return err
}

const chunk = 1 << 20

func (s *Slot) put(tx *sql.Tx, files []wake.Blob) error {
	for _, f := range files {
		if f.Message == "" || f.ID == "" || len(f.Data) > 50<<20 {
			return binding.ErrInvalid
		}
		if _, err := tx.Exec("DELETE FROM AssistantAttachment WHERE slot=? AND task=? AND name=?", s.key, f.Message, f.ID); err != nil {
			return err
		}
		for i := 0; i < max(1, len(f.Data)); i += chunk {
			data, err := seal(fmt.Sprintf("%s/%s/%s/%d", s.key, f.Message, f.ID, i/chunk), f.Data[i:min(i+chunk, len(f.Data))])
			if err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO AssistantAttachment(slot,task,name,part,payload) VALUES(?,?,?,?,?)", s.key, f.Message, f.ID, i/chunk, data); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *Slot) Attachment(msg, id string) ([]byte, error) {
	rows, err := s.db.sql.Query("SELECT part,payload FROM AssistantAttachment WHERE slot=? AND task=? AND name=? ORDER BY part", s.key, msg, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []byte
	count := 0
	for rows.Next() {
		var n int
		var raw, data []byte
		if err = rows.Scan(&n, &raw); err != nil {
			return nil, err
		}
		if n != count {
			return nil, binding.ErrInvalid
		}
		if err = open(fmt.Sprintf("%s/%s/%s/%d", s.key, msg, id, n), raw, &data); err != nil {
			return nil, err
		}
		if len(data) > chunk || len(result)+len(data) > 50<<20 {
			return nil, binding.ErrInvalid
		}
		result = append(result, data...)
		count++
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, errors.New("附件快照缺失")
	}
	return result, nil
}
