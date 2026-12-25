package protocol

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/box"
)

func testBox(t *testing.T) *Box {
	t.Helper()
	b, err := NewBox()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testPacket(t *testing.T, b *Box, transport, action string, at int64) ([]byte, *[32]byte) {
	t.Helper()
	pub, key, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server, err := rawURL.DecodeString(b.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	e := envelope{ID: rawURL.EncodeToString(pub[:])}
	var nonce [24]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	e.Nonce = rawURL.EncodeToString(nonce[:])
	raw, err := json.Marshal(map[string]any{"id": e.ID, "version": Version, "transport": transport, "action": action, "time": at, "roomId": "1002003004", "data": map[string]string{"text": "你好", "memberId": "假的"}})
	if err != nil {
		t.Fatal(err)
	}
	e.Data = rawURL.EncodeToString(box.Seal(nil, raw, &nonce, (*[32]byte)(server), key))
	raw, err = json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return raw, key
}

func TestOpenAndSeal(t *testing.T) {
	b := testBox(t)
	raw, key := testPacket(t, b, "ws", "subscribe", time.Now().UnixMilli())
	req, err := b.Open(raw, "ws")
	if err != nil {
		t.Fatal(err)
	}
	var packet envelope
	if err = json.Unmarshal(raw, &packet); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(packet.ID))
	if req.MemberID != rawURL.EncodeToString(want[:]) || req.RoomID != "1002003004" || req.Action != "subscribe" {
		t.Fatal("wrong subscription identity")
	}
	server, _ := rawURL.DecodeString(b.PublicKey())
	for seq := 1; seq <= 2; seq++ {
		response, err := req.Seal("在线", "", "")
		if err != nil {
			t.Fatal(err)
		}
		var out envelope
		if err = json.Unmarshal(response, &out); err != nil {
			t.Fatal(err)
		}
		nonce, _ := rawURL.DecodeString(out.Nonce)
		data, _ := rawURL.DecodeString(out.Data)
		plain, ok := box.Open(nil, data, (*[24]byte)(nonce), (*[32]byte)(server), key)
		var got struct {
			Request, Value string
			Seq            int
		}
		if !ok || json.Unmarshal(plain, &got) != nil || got.Seq != seq || got.Request != packet.Nonce || got.Value != "在线" {
			t.Fatal("bad response")
		}
	}
}

func TestOpenRejectsWrongEndpointAndExpiredRequests(t *testing.T) {
	b := testBox(t)
	now := time.Now().UnixMilli()
	for _, at := range []int64{0, now - 2*windowMS, now + 2*windowMS} {
		raw, _ := testPacket(t, b, "http", "send", at)
		if _, err := b.Open(raw, "http"); err == nil {
			t.Fatal("invalid timestamp accepted")
		}
	}
	raw, _ := testPacket(t, b, "http", "send", now)
	if _, err := b.Open(raw, "ws"); err == nil {
		t.Fatal("wrong transport accepted")
	}
	if _, err := testBox(t).Open(raw, "http"); err == nil {
		t.Fatal("accepted request sealed for earlier server")
	}
	ws, _ := testPacket(t, b, "ws", "send", now)
	if _, err := b.Open(ws, "ws"); err == nil {
		t.Fatal("WS accepted a send")
	}
	if _, err := b.Open(raw, "http"); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentOpenAcceptsPacketOnce(t *testing.T) {
	b := testBox(t)
	raw, _ := testPacket(t, b, "http", "join", time.Now().UnixMilli())
	var wg sync.WaitGroup
	ok := make(chan bool, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Open(raw, "http"); err == nil {
				ok <- true
			}
		}()
	}
	wg.Wait()
	if len(ok) != 1 {
		t.Fatalf("opened %d times", len(ok))
	}
}
