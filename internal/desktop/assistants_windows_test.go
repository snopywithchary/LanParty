package desktop

import (
	"encoding/json"
	"testing"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/protocol"
)

func TestAssistantRoutingAndLeave(t *testing.T) {
	m := New(t.TempDir(), Hooks{})
	m.Start()
	defer m.Close()
	sec, err := client.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := client.MemberID(sec)
	m.mu.Lock()
	m.volatile = true
	for _, k := range []string{"aa", "bb"} {
		a := profile.Account{Secret: sec, MemberID: uid, Key: k, Name: "小张", ServerID: "test", RoomID: "9000000001"}
		m.saved.Accounts = append(m.saved.Accounts, a)
		m.attach(k)
	}
	m.mu.Unlock()
	call := func(op, key, id string) (any, error) {
		data, _ := json.Marshal(map[string]any{"assistantId": id})
		return m.execute("assistant."+op, key, data)
	}
	id, err := call("new", "aa", "")
	if err != nil {
		t.Fatal(err)
	}
	token := id.(string)
	if token == "" || !protocol.ValidAssistant(token) {
		t.Fatal(id)
	}
	if _, err = call("studio", "aa", token); err != nil {
		t.Fatal(err)
	}
	if _, err = call("studio", "bb", token); err == nil {
		t.Fatal("foreign group access")
	}
	if _, err = call("studio", "aa", protocol.NewAssistantID()); err == nil {
		t.Fatal("unknown id")
	}
	if _, err = call("delete", "aa", token); err != nil {
		t.Fatal(err)
	}
	if _, err = call("studio", "aa", token); err == nil {
		t.Fatal("removed controller still available")
	}
	if _, err = m.leave("bb", "leave"); err != nil {
		t.Fatal(err)
	}
	if _, err = call("new", "bb", ""); err == nil {
		t.Fatal("new assistant outside group")
	}
}
