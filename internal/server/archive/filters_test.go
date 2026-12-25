package archive

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"tongpin.local/lan/internal/server/store"
)

func TestHistoryFilters(t *testing.T) {
	db, idx, group := searchStore(t)
	ctx := t.Context()
	send := func(uid, name, role, body string, files ...store.Attachment) store.Message {
		t.Helper()
		m, err := db.Send(ctx, store.Input{
			Sender: store.Sender{GroupID: group.ID, MemberID: uid, Role: role},
			From:   name, Text: body, RequestID: rand.Text(), Files: files,
		})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	mixed := send("uid1", "甲", "human", "合并附件",
		store.Attachment{ID: "photo", Name: "春节.PNG", Type: "application/octet-stream", Data: []byte{1}},
		store.Attachment{ID: "spec", Name: "规格.md", Data: []byte("首行\n采样率")})
	photo := send("uid2", "甲", "human", "协议 https://example.test/doc",
		store.Attachment{ID: "image", Name: "photo", Type: "image/jpeg", Data: []byte{2}})
	bot := send("uid1", "助手", "bot", "结果：HTTPS://example.test/path")
	send("uid3", "乙", "human", "无效 xhttps://example.test http://")
	publish(t, db, "9999999999", 1, store.Attachment{ID: "photo", Name: "春节.PNG", Data: []byte{3}})

	check := func(raw string, expected ...store.Message) []Hit {
		t.Helper()
		hits, err := idx.Search(ctx, group.ID, json.RawMessage(raw))
		if err != nil || len(hits) != len(expected) {
			t.Fatalf("%s: got %d want %d, %v", raw, len(hits), len(expected), err)
		}
		for i, m := range expected {
			if hits[i].Message.ID != m.ID {
				t.Fatal("wrong order or group", raw)
			}
		}
		return hits
	}
	hits := check(`{"kind":"image","from":"甲","q":"  "}`, photo, mixed)
	if len(hits[1].Matches) != 1 || hits[1].Matches[0].ID != "photo" {
		t.Fatal("wrong image in mixed message")
	}
	check(`{"kind":"image","uid":"uid2"}`, photo)
	check(`{"kind":"link"}`, bot, photo)
	check(`{"kind":"bot","uid":"uid1-bot"}`, bot)
	check(`{"kind":"bot","uid":"uid1"}`)
	check(fmt.Sprintf(`{"kind":"file","from":"甲","start":"%d","end":%d,"q":"合并"}`, mixed.TS, mixed.TS), mixed)
	if n, total := idx.Progress(group.ID); n == 0 || n != total {
		t.Fatal("keyword index not ready", n, total)
	}
	check(`{"kind":"image","q":"采样率"}`)
	check(`{"kind":"image","filename":"规格.md"}`)
	check(`{"kind":"file","filename":"规格.md","q":"无匹配"}`)
	hits = check(`{"kind":"file","filename":"规格.MD","q":"采样率"}`, mixed)
	if len(hits[0].Matches) != 1 || hits[0].Matches[0].Line != 2 {
		t.Fatal("lost attachment match")
	}
	counts, err := idx.Facets(ctx, group.ID, json.RawMessage(`{"q":"采样率","kind":"file"}`))
	if err != nil || counts.Total != 1 || len(counts.Senders) != 1 || counts.Senders[0].UID != "uid1" {
		t.Fatal(counts, err)
	}
	// Force a different local calendar date from UTC without setting a global time zone.
	utc := time.UnixMilli(photo.TS).UTC()
	offset := 14 * 60
	if utc.Hour() >= 12 {
		offset = -offset
	}
	date := utc.Add(-time.Duration(offset) * time.Minute)
	facets := func(start int64) Facets {
		t.Helper()
		raw := fmt.Sprintf(`{"kind":"image","uid":"uid2","year":%d,"month":%d,"offset":%d,"start":%d}`, date.Year(), date.Month(), offset, start)
		got, err := idx.Facets(ctx, group.ID, json.RawMessage(raw))
		if err != nil || !slices.Equal(got.Days, []int{date.Day()}) {
			t.Fatal(err, got)
		}
		return got
	}
	if got := facets(0); got.Total != 1 || len(got.Senders) != 2 || got.Senders[0].UID != "uid2" || got.Senders[1].UID != "uid1" {
		t.Fatal("same-name senders or groups mixed", got)
	}
	if got := facets(photo.TS + 1); got.Total != 0 || len(got.Senders) != 0 {
		t.Fatal("calendar and selected date should be independent", got)
	}
}

func TestHistoryInvalidFilters(t *testing.T) {
	_, idx, group := searchStore(t)
	for _, raw := range []string{`{"kind":"unknown"}`, `{"start":2,"end":1}`, `{"start":-1}`, `{"before":"NaN"}`} {
		if _, err := idx.Search(t.Context(), group.ID, json.RawMessage(raw)); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(raw, err)
		}
	}
	for _, raw := range []string{`{"month":1}`, `{"year":2026,"month":13}`, `{"offset":841}`} {
		if _, err := idx.Facets(t.Context(), group.ID, json.RawMessage(raw)); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(raw, err)
		}
	}
}

func TestHistoryCalendarTransitions(t *testing.T) {
	db, idx, group := searchStore(t)
	ctx := t.Context()
	publish(t, db, group.ID, 1)
	if err := idx.Build(ctx, group.ID); err != nil {
		t.Fatal(err)
	}
	v, _ := idx.groups.Load(group.ID)
	doc := &v.(*roomIndex).recent[0]
	for _, tc := range []struct{ month, changeDay, before, after int }{
		{3, 8, 300, 240},  // 23-hour day
		{11, 1, 240, 300}, // 25-hour day
	} {
		start := time.Date(2026, time.Month(tc.month), 1, 0, 0, 0, 0, time.UTC)
		bounds := make([]int64, start.AddDate(0, 1, -1).Day()+1)
		for i := range bounds {
			offset := tc.before
			if i >= tc.changeDay {
				offset = tc.after
			}
			bounds[i] = start.AddDate(0, 0, i).Add(time.Duration(offset) * time.Minute).UnixMilli()
		}
		request := func() json.RawMessage {
			data, err := json.Marshal(map[string]any{"q": "联调", "year": 2026, "month": tc.month, "offset": tc.before, "midnights": bounds})
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		raw := request()
		check := func(ms int64, days ...int) {
			t.Helper()
			// Set the timestamp of the synthetic cached message only.
			doc.message.TS = ms
			facets, err := idx.Facets(ctx, group.ID, raw)
			if err != nil || facets.Total != 1 || !slices.Equal(facets.Days, days) {
				t.Fatalf("month %d at %d: %v %v", tc.month, ms, facets, err)
			}
		}
		check(bounds[0] - 1)
		check(bounds[0], 1)
		check(bounds[tc.changeDay]-1, tc.changeDay)
		check(bounds[tc.changeDay], tc.changeDay+1)
		check(bounds[len(bounds)-1])
		bounds[1] = bounds[0]
		if _, err := idx.Facets(ctx, group.ID, request()); !errors.Is(err, store.ErrInvalid) {
			t.Fatal("invalid boundary accepted", err)
		}
		bounds = bounds[:2]
		if _, err := idx.Facets(ctx, group.ID, request()); !errors.Is(err, store.ErrInvalid) {
			t.Fatal("partial calendar accepted", err)
		}
	}
}
