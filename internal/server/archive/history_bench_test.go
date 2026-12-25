package archive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"tongpin.local/lan/internal/server/store"
)

// New indices model opening history after the server has discarded a room.
// The store stays open and all data is synthetic.
func BenchmarkBrowseHistory(b *testing.B) {
	db, err := store.Open(b.TempDir(), make([]byte, 32))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	group, err := db.CreateGroup(b.Context(), "合成群", "member", "甲")
	if err != nil {
		b.Fatal(err)
	}
	body := bytes.Repeat([]byte("TXT\n"), 1<<18)
	for i := range 120 {
		in := store.Input{
			Sender: store.Sender{GroupID: group.ID, MemberID: "member", Role: "human"},
			From:   "甲", Text: "查询聊天记录", RequestID: fmt.Sprintf("browse-%016d", i),
		}
		if i%30 == 0 {
			in.Files = []store.Attachment{{ID: in.RequestID, Name: "合成.txt", Data: body}}
		}
		if _, err := db.Send(b.Context(), in); err != nil {
			b.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, query string }{{"latest", "{}"}, {"older", `{"before":"71"}`}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				hits, err := New(db).Search(b.Context(), group.ID, json.RawMessage(tc.query))
				if err != nil || len(hits) != 50 {
					b.Fatal(len(hits), err)
				}
			}
		})
	}
}
