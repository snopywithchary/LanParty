package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"tongpin.local/lan/internal/desktop/binding"
	"tongpin.local/lan/internal/desktop/store"
	"tongpin.local/lan/internal/desktop/wake"
)

func TestPendingOutputCheckpointAtomic(t *testing.T) {
	dir, a, c := fixture(t)
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	slot := db.Slot(a, c.ID)
	state := binding.State{Config: &c}
	if err = slot.Save(a, state); err != nil {
		t.Fatal(err)
	}
	msg := wake.Message{ID: "source", Role: "human", Text: "提问"}
	raw, _ := json.Marshal([]wake.Message{msg})
	p := binding.Pending{Version: c.Version, ThreadID: c.Thread, Kind: "reply", ClientID: "client", TurnID: "turn", StartedAt: time.Now(), RequestID: "wake-source", Messages: raw}
	state.Pending = []binding.Pending{p}
	if err = slot.Save(a, state); err != nil {
		t.Fatal(err)
	}
	state.Pending[0].Outputs = []binding.Output{{Name: "结果.txt", Size: 2}}
	file := wake.Blob{Message: "source", ID: "output-0", Data: []byte("OK")}
	if err = slot.SaveWithFiles(a, state, []wake.Blob{file, {ID: "invalid"}}); err == nil {
		t.Fatal("invalid snapshot accepted")
	}
	saved, err := slot.Load(a)
	if err != nil || len(saved.Pending) != 1 || len(saved.Pending[0].Outputs) != 0 {
		t.Fatal("failed transaction left file reference")
	}
	if _, err = slot.Attachment("source", file.ID); err == nil {
		t.Fatal("partial write")
	}
	if err = slot.SaveWithFiles(a, state, []wake.Blob{file}); err != nil {
		t.Fatal(err)
	}
	state.Pending[0].Ready = true
	state.Pending[0].Attempted = true
	state.Pending[0].Files = []string{"aaaaaaaaaaaaaaaaaaaaaa"}
	if err = slot.Save(a, state); err != nil {
		t.Fatal(err)
	}
	if b, e := slot.Attachment(msg.ID, file.ID); e != nil || string(b) != "OK" {
		t.Fatal("lost bytes before receipt", e)
	}
	state.Pending[0].Outputs[0].Name = "冒名.txt"
	if err = slot.Save(a, state); err == nil {
		t.Fatal("changed frozen reply")
	}
	state.Pending = nil
	if err = slot.Save(a, state); err != nil {
		t.Fatal(err)
	}
	if _, err = slot.Attachment(msg.ID, file.ID); err == nil {
		t.Fatal("stale output after receipt")
	}
}
