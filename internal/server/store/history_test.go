package store

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestHistoryPaging(t *testing.T) {
	s := openTest(t, t.TempDir())
	ctx := t.Context()
	in := sample()
	group := in.GroupID
	in.Assistants = []byte(`[{"name":"项目助手","role":"bot"}]`)
	if n, err := s.LatestSeq(ctx, group); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	var saved []Message
	for i := 1; i <= 5; i++ {
		in.RequestID = fmt.Sprintf("history-%012d", i)
		in.Text = fmt.Sprintf("消息 %d", i)
		m, err := s.Send(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		saved = append(saved, m)
		in.ReplyTo = m.ID
		in.Files = nil
	}
	in.GroupID = "2222222222"
	in.ReplyTo = ""
	if _, err := s.Send(ctx, in); err != nil {
		t.Fatal(err)
	}
	for g, want := range map[string]int64{group: 5, in.GroupID: 1, "empty": 0} {
		if n, err := s.LatestSeq(ctx, g); err != nil || n != want {
			t.Fatalf("group %s: got %d want %d err %v", g, n, want, err)
		}
	}
	for _, tc := range []struct {
		before int64
		limit  int
		want   []Message
	}{
		{0, 2, saved[3:]}, {4, 2, saved[1:3]}, {2, 2, saved[:1]}, {1, 2, saved[:0]}, {6, 1, saved[4:]}, {0, 100, saved},
	} {
		got, err := s.Before(ctx, group, tc.before, tc.limit)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("before %d limit %d: got %+v err %v", tc.before, tc.limit, got, err)
		}
	}
	for _, limit := range []int{-1, 0, 101} {
		if _, err := s.Before(ctx, group, 0, limit); !errors.Is(err, ErrInvalid) {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
	if _, err := s.Before(ctx, group, -1, 1); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if got, err := s.FindMessage(ctx, group, saved[0].ID); err != nil || !reflect.DeepEqual(got, saved[0]) {
		t.Fatal(got, err)
	}
	for g, id := range map[string]string{in.GroupID: saved[0].ID, group: "unknown"} {
		if _, err := s.FindMessage(ctx, g, id); !errors.Is(err, ErrMissing) {
			t.Fatal(g, id, err)
		}
	}
}

func TestHistoryRejectsCorruptPayload(t *testing.T) {
	s := openTest(t, t.TempDir())
	ctx := t.Context()
	in := sample()
	m, err := s.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.db.Model(&messageRow{}).Where("group_id = ? AND id = ?", in.GroupID, m.ID).Update("payload", []byte("corrupt")).Error; err != nil {
		t.Fatal(err)
	}
	if page, err := s.Before(ctx, in.GroupID, 0, 1); err == nil || page != nil {
		t.Fatal("accepted corrupt page")
	}
	if got, err := s.FindMessage(ctx, in.GroupID, m.ID); err == nil || errors.Is(err, ErrMissing) || got.ID != "" {
		t.Fatal("did not report corrupted message", err)
	}
}
