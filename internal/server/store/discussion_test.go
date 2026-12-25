package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
)

// Recreate the pre-discussion database shape in a disposable test directory.
// Older message payloads and their receipts must stay byte-for-byte unchanged.
func TestIndexExistingRepliesOnUpgrade(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	s, e := Open(dir, testKey)
	if e != nil {
		t.Fatal(e)
	}
	in := sample()
	in.Role = "human"
	in.Files = nil
	var root, last Message
	for i := 0; i < 3; i++ {
		in.RequestID = fmt.Sprintf("upgrade-reply-%06d", i)
		in.ReplyTo = last.ID
		last, e = s.Send(ctx, in)
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			root = last
		}
	}
	var rows []messageRow
	if e = s.db.Order("seq").Find(&rows).Error; e != nil {
		t.Fatal(e)
	}
	for i := range rows {
		row := &rows[i]
		p, e := s.decode(*row)
		if e != nil {
			t.Fatal(e)
		}
		p.DiscussionID = ""
		raw, _ := json.Marshal(p)
		row.Payload = s.seal.Seal(nil, nil, raw, row.label())
		if e = s.db.Save(row).Error; e != nil {
			t.Fatal(e)
		}
	}
	if e = s.db.Migrator().DropTable(&discussionLink{}, &Discussion{}); e != nil {
		t.Fatal(e)
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	s = openTest(t, dir)
	found, e := s.FindMessage(ctx, in.GroupID, last.ID)
	if e != nil || found.Root() != root.ID {
		t.Fatal("old reply disconnected from original question", e)
	}
	receipt, e := s.Receipt(ctx, in.Sender, in.RequestID)
	if e != nil || receipt.ID != last.ID || receipt.Root() != root.ID {
		t.Fatal("receipt no longer matches", e)
	}
	in.RequestID = "upgrade-reply-after"
	in.ReplyTo = last.ID
	posted, e := s.Send(ctx, in)
	if e != nil || posted.Root() != root.ID {
		t.Fatal("new reply started an unrelated discussion", e)
	}
	list, e := s.DiscussionPage(ctx, in.GroupID, root.ID, 0)
	if e != nil || len(list) != 4 || list[2].Root() != root.ID {
		t.Fatal("incomplete historical discussion", len(list), e)
	}
	var after []messageRow
	if e = s.db.Order("seq").Limit(3).Find(&after).Error; e != nil {
		t.Fatal(e)
	}
	for i, r := range rows {
		if !bytes.Equal(r.Payload, after[i].Payload) {
			t.Fatal("rewrote immutable history")
		}
	}
}

func TestDiscussionPagingCountsRootOnce(t *testing.T) {
	s := openTest(t, t.TempDir())
	in := sample()
	in.Files = nil
	in.Role = "human"
	var root string
	for i := 0; i < 103; i++ {
		in.RequestID = fmt.Sprintf("human-reply-%06d", i)
		m, e := s.Send(t.Context(), in)
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			root = m.ID
		}
		in.ReplyTo = m.ID
	}
	first, e := s.DiscussionPage(t.Context(), in.GroupID, root, 0)
	if e != nil || len(first) != 100 || first[0].ID != root || first[99].Seq != 100 {
		t.Fatal("wrong size of first page", len(first), e)
	}
	last, e := s.DiscussionPage(t.Context(), in.GroupID, root, first[99].Seq)
	if e != nil || len(last) != 3 || last[0].Seq != 101 || last[2].Seq != 103 {
		t.Fatal("page overlap or gap", len(last), e)
	}
}

func TestRepeatedTextWithoutAnAssistantInvitationDoesNotPause(t *testing.T) {
	for _, text := range []string{"联系 test@example.com", "@已离线助手 需核对", "@本人助手 我再看看"} {
		t.Run(text, func(t *testing.T) {
			s := openTest(t, t.TempDir())
			in := sample()
			in.Files = nil
			start, err := s.Send(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			in.ReplyTo = start.ID
			in.Assistants = json.RawMessage(`[{"name":"本人助手","role":"bot","uid":"user-A-bot"},{"name":"对方助手","role":"bot","uid":"user-B-bot"}]`)
			for i, reply := range []string{text, "@本人助手 再检查", text} {
				in.Text = reply
				in.MemberID = []string{"user-A", "user-B"}[i%2]
				in.RequestID = fmt.Sprintf("check-other-text-%d", i)
				m, err := s.Send(t.Context(), in)
				if err != nil {
					t.Fatal(err)
				}
				if m.DiscussionState != "" {
					t.Fatal("non-invitation paused a conversation")
				}
				in.ReplyTo = m.ID
			}
		})
	}
}
