package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type auditFixture struct {
	s        *Store
	one, two Message
	other    Group
	path     string
	token    string
}

func newAuditFixture(t *testing.T) auditFixture {
	t.Helper()
	ctx := t.Context()
	s := openTest(t, t.TempDir())
	in := sample()
	g, err := s.CreateGroup(ctx, "仅测试群", in.MemberID, "甲")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateGroup(ctx, "其他群", "other", "乙")
	if err != nil {
		t.Fatal(err)
	}
	in.GroupID = g.ID
	one, err := s.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Files[0].ID = "retry"
	if _, err = s.Send(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.Role = "human"
	in.ReplyTo = one.ID
	in.Files = nil
	two, err := s.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(s.files)
	if err != nil || len(entries) != 1 {
		t.Fatal(err)
	}
	token := entries[0].Name()
	return auditFixture{s, one, two, other, filepath.Join(s.files, token), token}
}

func (f auditFixture) summarize(t *testing.T) {
	t.Helper()
	raw, err := json.Marshal(summaryAnswer(f.one.ID))
	if err != nil {
		t.Fatal(err)
	}
	result, err := validateSummary(raw, []Message{f.one}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := summaryReceipt{UID: f.one.MemberID, Device: "11111111-1111-1111-1111-111111111111", Lease: "lease", Revision: summaryRevision{ID: "job", Version: 1, At: 1, Start: 0, End: 1, summaryResult: result}}
	if err = f.s.recordSummary(f.s.db, f.one.GroupID, summaryState{}, r); err != nil {
		t.Fatal(err)
	}
}

func TestAuditSnapshot(t *testing.T) {
	f := newAuditFixture(t)
	f.summarize(t)
	if err := f.s.EndGroup(t.Context(), f.one.GroupID, f.one.MemberID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.s.files, "unreferenced"), []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := f.s.Audit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.ServerID != f.s.ServerID() || len(report.Groups) != 2 || len(report.Objects) != 1 || report.Objects[0] != f.token {
		t.Fatal("incorrect object list or identity")
	}
	g := report.Groups[0]
	if !g.Ended {
		g = report.Groups[1]
	}
	if !g.Ended || g.ID != f.one.GroupID || g.Messages != 2 || g.Members != 1 || g.FirstID != f.one.ID || g.LastID != f.two.ID || g.Receipts != 2 ||
		g.Bytes != int64(f.one.Files[0].Size) || g.Files != 1 || g.Revisions != 1 || g.Through != 1 || g.Pending != 1 || g.Knowledge != 1 || len(g.Fingerprint) != 64 {
		t.Fatal("incorrect group totals", g)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{f.one.Text, f.one.From, f.one.Files[0].Name, f.one.RequestID, f.token, "仅测试群"} {
		if bytes.Contains(raw, []byte(s)) {
			t.Fatal("audit exposed private metadata")
		}
	}
	if _, err = f.s.AuditFiles(t.Context(), t.TempDir()); err == nil {
		t.Fatal("accepted empty backup source")
	}
	again, err := f.s.AuditFiles(t.Context(), f.s.files)
	if err != nil || !reflect.DeepEqual(report, again) {
		t.Fatal("unstable audit", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = f.s.Audit(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestAuditImportedPrefix(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir)
	ctx := t.Context()
	key := strings.Repeat("a", 64)
	owner := "CQ" + strings.Repeat("A", 41)
	const group = "1234567890"
	// Model the on-disk V2 prefix without shipping a historical importer.
	uid := ownerID(owner)
	groupRecord := groupRow{ID: group, OwnerID: uid}
	groupRecord.Title = s.seal.Seal(nil, nil, []byte("旧群"), groupLabel(group, uid, false))
	if err := s.db.Create(&groupRecord).Error; err != nil {
		t.Fatal(err)
	}
	cursor := int64(3)
	row := messageRow{ID: "first", GroupID: group, MemberID: uid, Role: "human", Seq: 1, LegacyCursor: &cursor}
	body, err := json.Marshal(payload{Message: Message{Sender: Sender{GroupID: group, MemberID: uid, Role: "human"}, ID: row.ID, Seq: 1, TS: 1, Text: "旧记录", From: "甲"}})
	if err != nil {
		t.Fatal(err)
	}
	row.Payload = s.seal.Seal(nil, nil, body, row.label())
	if err = s.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	mapping := legacyGroupRow{GroupID: group, Source: key}
	raw, err := json.Marshal(LegacyMapping{Key: key, ID: group, Format: "host", FirstID: row.ID, LastID: row.ID, Messages: 1})
	if err != nil {
		t.Fatal(err)
	}
	mapping.Payload = s.seal.Seal(nil, nil, raw, mapping.label())
	if err = s.db.Create(&mapping).Error; err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir)
	if s.VerifyHostSource(ctx, group, key) != nil || s.VerifyHostSource(ctx, group, strings.Repeat("b", 64)) == nil {
		t.Fatal("owner recovery must match the authenticated group source")
	}
	initial, err := s.Audit(ctx)
	if err != nil || len(initial.Groups) != 1 || initial.Groups[0].Members != 0 {
		t.Fatal("invalid imported owner", err)
	}
	in := sample()
	in.GroupID = group
	in.ReplyTo = "first"
	if _, err = s.JoinGroup(ctx, group, in.MemberID, "乙"); err != nil {
		t.Fatal(err)
	}
	m, err := s.Send(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.Audit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g := next.Groups[0]
	if g.Key != key || g.Format != "host" || g.Messages != 2 || g.FirstID != "first" || g.LastID != m.ID || g.Fingerprint == initial.Groups[0].Fingerprint {
		t.Fatal("lost imported prefix or new data")
	}
	if err = s.db.Where("group_id = ?", group).Delete(&legacyGroupRow{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = s.Audit(ctx); err == nil {
		t.Fatal("accepted missing mapping")
	}
}

func TestAuditIncludesDiscussionControls(t *testing.T) {
	f := newAuditFixture(t)
	before, err := f.s.Audit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.ControlDiscussion(t.Context(), f.one.GroupID, f.one.ID, f.one.MemberID, f.one.MemberID, "paused"); err != nil {
		t.Fatal(err)
	}
	after, err := f.s.Audit(t.Context())
	if err != nil || reflect.DeepEqual(before, after) {
		t.Fatal("a paused discussion must be preserved by backup verification", err)
	}
}

func TestAuditRejectsDamage(t *testing.T) {
	for name, damage := range map[string]func(auditFixture) error{
		"missing-object":   func(f auditFixture) error { return os.Remove(f.path) },
		"truncated-object": func(f auditFixture) error { return os.Truncate(f.path, 4) },
		"wrong-digest": func(f auditFixture) error {
			other := bytes.Repeat([]byte("x"), f.one.Files[0].Size)
			return os.WriteFile(f.path, f.s.seal.Seal(nil, nil, other, []byte("file/"+f.token)), 0600)
		},
		"wrong-database-key": func(f auditFixture) error {
			return f.s.db.Model(&schemaVersion{}).Where("version = ?", 3).Update("key_check", []byte("bad")).Error
		},
		"bad-member": func(f auditFixture) error {
			return f.s.db.Model(&membership{}).Where("group_id = ?", f.one.GroupID).Update("name", []byte("bad")).Error
		},
		"sequence-gap": func(f auditFixture) error {
			return f.s.db.Where("group_id = ? AND seq = ?", f.one.GroupID, 1).Delete(&messageRow{}).Error
		},
		"bad-receipt": func(f auditFixture) error {
			return f.s.db.Model(&messageRow{}).Where("group_id = ? AND seq = ?", f.one.GroupID, 1).Update("request_id", "other-000000000000").Error
		},
		"bad-reference": func(f auditFixture) error {
			var row messageRow
			if err := f.s.db.Where("group_id = ? AND seq = ?", f.one.GroupID, 1).Take(&row).Error; err != nil {
				return err
			}
			p, err := f.s.decode(row)
			if err != nil {
				return err
			}
			p.ReplyTo = f.two.ID
			raw, err := json.Marshal(p)
			if err != nil {
				return err
			}
			return f.s.db.Model(&row).Update("payload", f.s.seal.Seal(nil, nil, raw, row.label())).Error
		},
		"invalid-summary-source": func(f auditFixture) error {
			var row summaryRevisionRow
			if err := f.s.db.Where("group_id = ?", f.one.GroupID).Take(&row).Error; err != nil {
				return err
			}
			r, err := f.s.revision(row)
			if err != nil {
				return err
			}
			r.Revision.BatchNotes, err = json.Marshal([]summaryItem{{Text: "错误引用", SourceIDs: []string{f.two.ID}}})
			if err != nil {
				return err
			}
			raw, err := json.Marshal(r)
			if err != nil {
				return err
			}
			return f.s.db.Model(&row).Update("payload", f.s.seal.Seal(nil, nil, raw, row.label())).Error
		},
		"missing-discussion": func(f auditFixture) error {
			return f.s.db.Where("group_id=?", f.one.GroupID).Delete(&discussionLink{}).Error
		},
		"wrong-discussion": func(f auditFixture) error {
			return f.s.db.Model(&discussionLink{}).Where("group_id=?", f.one.GroupID).Update("root", f.two.ID).Error
		},
		"control-on-reply": func(f auditFixture) error {
			return f.s.db.Create(&Discussion{GroupID: f.one.GroupID, Root: f.two.ID, State: "ended", Through: f.two.Seq}).Error
		},
		"missing-index-entry": func(f auditFixture) error {
			return f.s.db.Where("group_id = ? AND id = ?", f.one.GroupID, "v1").Delete(&fileRow{}).Error
		},
		"orphan-index": func(f auditFixture) error {
			return f.s.db.Model(&fileRow{}).Where("group_id = ?", f.one.GroupID).Update("group_id", "orphan").Error
		},
		"cross-group-files": func(f auditFixture) error {
			return f.s.db.Model(&fileRow{}).Where("group_id = ?", f.one.GroupID).Update("group_id", f.other.ID).Error
		},
		"bad-retry": func(f auditFixture) error {
			return f.s.db.Model(&fileRow{}).Where("group_id = ? AND id = ?", f.one.GroupID, "retry").Update("retry_of", "missing").Error
		},
		"bad-progress": func(f auditFixture) error {
			state, err := f.s.readSummary(f.s.db, f.one.GroupID)
			if err != nil {
				return err
			}
			state.Through = 2
			return f.s.saveSummary(f.s.db, f.one.GroupID, state)
		},
		"bad-knowledge": func(f auditFixture) error {
			rows, err := f.s.knowledgeRows(f.s.db, f.one.GroupID)
			if err != nil {
				return err
			}
			rows[0].Item.SourceIDs = []string{"missing"}
			return f.s.saveKnowledge(f.s.db, &rows[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAuditFixture(t)
			f.summarize(t)
			if err := damage(f); err != nil {
				t.Fatal(err)
			}
			report, err := f.s.Audit(t.Context())
			if err == nil || len(report.Groups) != 0 || len(report.Objects) != 0 {
				t.Fatal("damage accepted")
			}
			if strings.Contains(err.Error(), f.one.Text) || strings.Contains(err.Error(), f.token) {
				t.Fatal("leaked record details")
			}
		})
	}
}
