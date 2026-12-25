package desktop

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/profile"
	"tongpin.local/lan/internal/server"
	"tongpin.local/lan/internal/server/store"
)

func recoveryServer(t *testing.T, ownerID, hostSource string) (address, serverID, roomID string) {
	t.Helper()
	dir := t.TempDir()
	key := make([]byte, 32)
	db, err := store.Open(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	group, err := db.CreateGroup(t.Context(), "身份迁移群", ownerID, "小林")
	if err != nil {
		t.Fatal(err)
	}
	if hostSource != "" {
		// A synthetic V2 row in the format left by the one-time conversion.
		// A second group with the same owner must not be accepted instead.
		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatal(err)
		}
		seal, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(store.LegacyMapping{ID: group.ID, Format: "host", Key: hostSource})
		if err != nil {
			t.Fatal(err)
		}
		row := seal.Seal(nil, nil, payload, []byte("legacy/"+group.ID+"/"+hostSource))
		conn, err := sql.Open("sqlite", filepath.Join(dir, "tongpin.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err = conn.ExecContext(t.Context(), "INSERT INTO legacy_group_rows (group_id,source,payload) VALUES (?,?,?)", group.ID, hostSource, row); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	assets := fstest.MapFS{}
	for _, name := range []string{"index.html", "diagram.html", "client.js", "diagram.js", "mark.svg", "style.css"} {
		assets[name] = &fstest.MapFile{}
	}
	address = listener.Addr().String()
	srv, err := server.New(db, address, assets)
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, listener) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return address, db.ServerID(), group.ID
}

// Use the original Windows envelope, independent of the new profile writer.
func legacyMembership(t *testing.T, path, address, roomID, key, secret string) []byte {
	t.Helper()
	plain, err := json.Marshal(map[string]any{
		"device": "previous-device", "current": key,
		"accounts": []map[string]any{
			{"key": key, "name": "小林", "title": "旧群名", "address": address, "roomId": roomID, "secret": secret},
			{"key": "already-left", "name": "小林", "address": address, "roomId": "0123456789", "secret": secret, "left": true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return writeOldEnvelope(t, path, plain)
}

func writeOldEnvelope(t *testing.T, path string, plain []byte) []byte {
	t.Helper()
	defer clear(plain)
	src := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var dst windows.DataBlob
	if err := windows.CryptProtectData(&src, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &dst); err != nil {
		t.Fatal(err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(dst.Data)))
	raw := bytes.Clone(unsafe.Slice(dst.Data, dst.Size))
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return raw
}

type recoverySnapshot struct {
	Groups []struct{ Key string }
	Legacy []struct{ Key, Address, RoomID string }
	Active *struct {
		Key, UID, Me, Title string
		Owner, Online       bool
	}
}

func TestManagerRecoverLegacyMembership(t *testing.T) {
	checkRecoveredIdentity(t, false)
}

func TestManagerRecoverSingleHost(t *testing.T) {
	checkRecoveredIdentity(t, true)
}

func checkRecoveredIdentity(t *testing.T, host bool) {
	t.Helper()
	dir := t.TempDir()
	key := "10000000-0000-4000-8000-000000000001"
	secret, err := client.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	uid, err := client.MemberID(secret)
	if err != nil {
		t.Fatal(err)
	}
	const ref = "test-local-host"
	if host {
		key = profile.HostKey(ref)
	}
	address, serverID, roomID := recoveryServer(t, uid, profile.HostSource(key))
	oldAddress, oldRoomID := address, roomID
	legacyPath := filepath.Join(dir, "memberships.dat")
	var original []byte
	if host {
		oldAddress, oldRoomID = "", ""
		legacyPath = filepath.Join(dir, "codex-resume.dat")
		plain, err := json.Marshal(map[string]any{
			"v": 1, "title": "旧群名", "people": []any{},
			"account": map[string]string{"op": "host", "name": "小林", "ref": ref, "secret": secret},
			"binding": map[string]any{"remember": true, "name": "助手", "allMembers": true, "root": dir, "thread": "01020304-1234-5678-9012-000000000001"},
		})
		if err != nil {
			t.Fatal(err)
		}
		original = writeOldEnvelope(t, legacyPath, plain)
	} else {
		original = legacyMembership(t, legacyPath, address, roomID, key, secret)
	}
	start := func() *Manager {
		m := New(dir, Hooks{})
		m.Start()
		t.Cleanup(func() {
			if err := m.Close(); err != nil {
				t.Error(err)
			}
		})
		return m
	}
	m := start()
	snapshot := func() recoverySnapshot {
		t.Helper()
		state := command(t, m, "state", "", "{}")
		raw, err := json.Marshal(state.Value)
		if err != nil || bytes.Contains(raw, []byte(secret)) {
			t.Fatal("invalid or sensitive public snapshot")
		}
		var s recoverySnapshot
		if err = json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	pending := func() {
		t.Helper()
		s := snapshot()
		if len(s.Groups) != 0 || s.Active != nil || len(s.Legacy) != 1 || s.Legacy[0].Key != key || s.Legacy[0].RoomID != oldRoomID || s.Legacy[0].Address != oldAddress {
			t.Fatal("legacy identity was auto-joined, lost or confused with the left group")
		}
	}
	args := func(id, room string) string {
		data, err := json.Marshal(map[string]string{"address": address, "roomId": room, "serverId": id, "name": "其他名字"})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	pending()
	if id := command(t, m, "probe", "", args("", roomID)).Value; id != serverID {
		t.Fatal("probe did not return the running server ID")
	}
	for _, bad := range []string{args("other-server", roomID), args("", roomID), args(serverID, "0123456789")} {
		if r := m.Bridge().Execute("recover", key, bad); r.Code == "" {
			t.Fatal("mismatched server or room accepted")
		}
		pending()
	}
	if host {
		other, otherID, otherRoom := recoveryServer(t, uid, profile.HostSource(profile.HostKey("different-ref")))
		bad, err := json.Marshal(map[string]string{"address": other, "serverId": otherID, "roomId": otherRoom})
		if err != nil {
			t.Fatal(err)
		}
		if r := m.Bridge().Execute("recover", key, string(bad)); r.Code == "" {
			t.Fatal("accepted a different group belonging to the same owner")
		}
		pending()
	}

	command(t, m, "recover", key, args(serverID, roomID))
	command(t, m, "select", key, "{}")
	verifyOwner := func() {
		t.Helper()
		s := snapshot()
		if len(s.Legacy) != 0 || len(s.Groups) != 1 || s.Groups[0].Key != key || s.Active == nil ||
			s.Active.Key != key || s.Active.UID != uid || !s.Active.Owner || s.Active.Me != "小林" || s.Active.Title != "身份迁移群" {
			t.Fatal("recovery failed to preserve the original owner's key and identity")
		}
	}
	verifyOwner()
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := profile.Open(dir).Load()
	if err != nil || len(saved.Accounts) != 1 || saved.Accounts[0].ServerID != serverID ||
		saved.Accounts[0].Secret != secret || saved.Accounts[0].MemberID != uid || saved.Accounts[0].Left || saved.Current != key {
		t.Fatalf("recovered identity was not saved: %v", err)
	}

	m = start()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if a := snapshot().Active; a != nil && a.Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recovered account did not reconnect")
		}
		time.Sleep(25 * time.Millisecond)
	}
	verifyOwner()
	command(t, m, "leave", key, "{}")
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err = profile.Open(dir).Load()
	if err != nil || len(saved.Accounts) != 1 || !saved.Accounts[0].Left || saved.Current != "" {
		t.Fatalf("explicit leave was not persisted: %v", err)
	}
	m = start()
	if s := snapshot(); len(s.Groups) != 0 || len(s.Legacy) != 0 || s.Active != nil {
		t.Fatal("restart resurrected the left group")
	}
	if r := m.Bridge().Execute("select", key, "{}"); r.Code == "" {
		t.Fatal("left group was still selectable")
	}
	if r := m.Bridge().Execute("recover", key, args(serverID, roomID)); r.Code == "" {
		t.Fatal("stale legacy recovery replaced an explicit leave")
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(legacyPath); err != nil || !bytes.Equal(got, original) {
		t.Fatal("legacy source was modified")
	}
}
