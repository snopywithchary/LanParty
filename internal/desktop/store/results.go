package store

import (
	"database/sql"
	"encoding/json"
	"slices"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/desktop/wake"
)

// Only an explicit refusal before turn creation permits a return to the
// queue. A missing acknowledgement must keep its original running record.
func (s *Slot) Rejected(a profile.Account, p binding.Pending) error {
	if !s.valid(a) || a.Left || p.Attempted || p.TurnID != "" || p.Kind == "group" {
		return binding.ErrInvalid
	}
	return s.db.change(func(tx *sql.Tx) error {
		v, err := s.read(tx)
		if err != nil {
			return err
		}
		pending := v.Record.State.Pending
		index := slices.IndexFunc(pending, func(j binding.Pending) bool {
			return j.ClientID == p.ClientID && j.Version == p.Version && j.ThreadID == p.ThreadID && j.RequestID == p.RequestID && j.TurnID == "" && !j.Attempted
		})
		if index < 0 {
			return binding.ErrInvalid
		}
		var messages []wake.Message
		if json.Unmarshal(pending[index].Messages, &messages) != nil || len(messages) == 0 {
			return binding.ErrInvalid
		}
		v.Record.State.Pending = slices.Delete(pending, index, index+1)
		if err = s.write(tx, v); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE Assistant SET paused=1 WHERE slot=?", s.key); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE AssistantTask SET position=position+? WHERE slot=? AND state='queued'", len(messages), s.key); err != nil {
			return err
		}
		for i, m := range messages {
			key := "queue/" + m.ID
			if _, err = tx.Exec("INSERT INTO AssistantTask(slot,id,state,position) VALUES(?,?,'queued',?)", s.key, key, i); err != nil {
				return err
			}
			if err = s.input(tx, key, 0, m.ID, m); err != nil {
				return err
			}
		}
		return nil
	})
}
func (s *Slot) Failed(id, reason string) error {
	if id == "" || reason == "" {
		return binding.ErrInvalid
	}
	key := "done/" + id
	payload, err := seal(s.key+"/"+key, reason)
	if err != nil {
		return err
	}
	_, err = s.db.sql.Exec(`INSERT INTO AssistantTask(slot,id,state,position,payload) VALUES(?,?,'failed',0,?)
 ON CONFLICT(slot,id) DO UPDATE SET state='failed',payload=excluded.payload`, s.key, key, payload)
	return err
}
func (s *Slot) Failures() ([]string, error) {
	rows, err := s.db.sql.Query("SELECT id,payload FROM AssistantTask WHERE slot=? AND state='failed' ORDER BY rowid DESC LIMIT 50", s.key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var id, detail string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err = open(s.key+"/"+id, raw, &detail); err != nil {
			return nil, err
		}
		result = append(result, detail)
	}
	return result, rows.Err()
}
func (s *Slot) ClearFailures() error {
	_, err := s.db.sql.Exec("UPDATE AssistantTask SET state='done',payload=NULL WHERE slot=? AND state='failed'", s.key)
	return err
}
