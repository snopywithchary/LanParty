package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
)

var groupNumber = regexp.MustCompile("^[1-9][0-9]{9}$")

func sourceKey(key string) bool {
	b, err := hex.DecodeString(key)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == key
}

type AuditReport struct {
	ServerID string       `json:"serverId"`
	Groups   []GroupAudit `json:"groups"`
	Objects  []string     `json:"-"`
}

type GroupAudit struct {
	Key         string `json:"key,omitempty"`
	Format      string `json:"format,omitempty"`
	ID          string `json:"id"`
	Ended       bool   `json:"ended"`
	Members     int64  `json:"members"`
	Messages    int64  `json:"messages"`
	FirstID     string `json:"firstId"`
	LastID      string `json:"lastId"`
	Receipts    int64  `json:"receipts"`
	Files       int64  `json:"files"`
	Bytes       int64  `json:"bytes"`
	Maintainers int64  `json:"maintainers"`
	Knowledge   int64  `json:"knowledge"`
	Revisions   int64  `json:"revisions"`
	Through     int64  `json:"through"`
	Pending     int64  `json:"pending"`
	Fingerprint string `json:"fingerprint"`
}

func (s *Store) Audit(ctx context.Context) (AuditReport, error) {
	return s.AuditFiles(ctx, s.files)
}

// AuditFiles checks a database snapshot against the source object directory
// before a backup copies anything. A failed audit never returns a partial list.
func (s *Store) AuditFiles(ctx context.Context, filesDir string) (AuditReport, error) {
	report := AuditReport{ServerID: s.serverID, Groups: []GroupAudit{}, Objects: []string{}}
	objects := make(map[string]verifiedObject)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.auditSchema(tx); err != nil {
			return err
		}
		mappings, err := s.legacyMappings(tx)
		if err != nil {
			return errors.New("cannot verify legacy mappings")
		}
		byID := make(map[string]LegacyMapping, len(mappings))
		for _, m := range mappings {
			if !sourceKey(m.Key) || m.Format != "hub" && m.Format != "host" || m.Messages < 0 || m.Staged < 0 || m.Orphans < 0 {
				return errors.New("invalid legacy mapping")
			}
			byID[m.ID] = m
		}
		var ids []string
		if err := tx.Model(&groupRow{}).Order("id").Pluck("id", &ids).Error; err != nil {
			return errors.New("cannot read groups")
		}
		for i, id := range ids {
			g, err := s.getGroup(tx, id)
			if err != nil || !groupNumber.MatchString(g.ID) || g.OwnerID == "" || !utf8.ValidString(g.Title) || strings.TrimSpace(g.Title) == "" || summaryLength(g.Title) > 36 {
				return fmt.Errorf("group %d: invalid group record", i+1)
			}
			sum := sha256.New()
			a := groupCheck{
				GroupAudit: GroupAudit{ID: id, Ended: g.Ended},
				legacy:     byID[id],
				members:    map[string]bool{},
				seq:        map[string]int64{},
				files:      map[string]auditFile{},
				hash:       json.NewEncoder(sum),
			}
			if err = a.check(ctx, tx, s, g, filesDir, objects); err != nil {
				return fmt.Errorf("group %d: %w", i+1, err)
			}
			a.Fingerprint = hex.EncodeToString(sum.Sum(nil))
			report.Groups = append(report.Groups, a.GroupAudit)
		}
		if !s.legacyObjects {
			return s.checkObjectIndex(tx, objects)
		}
		return nil
	})
	if ctx.Err() != nil {
		return AuditReport{}, ctx.Err()
	}
	if err != nil {
		return AuditReport{}, err
	}
	for token := range objects {
		report.Objects = append(report.Objects, token)
	}
	slices.Sort(report.Objects)
	return report, nil
}

func (s *Store) auditSchema(tx *gorm.DB) error {
	var result []string
	if tx.Raw("PRAGMA integrity_check").Scan(&result).Error != nil || !slices.Equal(result, []string{"ok"}) {
		return errors.New("SQLite integrity check failed")
	}
	var violations int64
	if tx.Raw("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&violations).Error != nil || violations != 0 {
		return errors.New("SQLite foreign key check failed")
	}
	var headers []schemaVersion
	version := 5
	if s.legacyObjects {
		version = 4
	}
	if tx.Order("version").Find(&headers).Error != nil || len(headers) == 0 || headers[len(headers)-1].Version != version {
		return errors.New("invalid database header")
	}
	for _, h := range headers {
		id, err := s.seal.Open(nil, nil, h.KeyCheck, fmt.Appendf(nil, "tongpin/schema/%d", h.Version))
		if err != nil || h.Version < 1 || h.Version > 1 && (s.serverID == "" || string(id) != s.serverID) {
			return errors.New("database key or server identity mismatch")
		}
	}
	for _, name := range []string{"by_request", "by_id", "by_legacy_cursor"} {
		if !tx.Migrator().HasIndex(&messageRow{}, name) {
			return errors.New("missing message index")
		}
	}
	groups := tx.Model(&groupRow{}).Select("id")
	for _, model := range []any{&membership{}, &messageRow{}, &discussionLink{}, &Discussion{}, &fileRow{}, &knowledgeMaintainer{}, &knowledgeRow{}, &summaryStateRow{}, &summaryRevisionRow{}, &legacyGroupRow{}} {
		var n int64
		if tx.Model(model).Where("group_id IS NULL OR group_id NOT IN (?)", groups).Count(&n).Error != nil || n != 0 {
			return errors.New("invalid or orphaned group records")
		}
	}
	return nil
}

type auditFile struct {
	file    File
	message string
}

type groupCheck struct {
	GroupAudit
	legacy  LegacyMapping
	members map[string]bool
	seq     map[string]int64
	files   map[string]auditFile
	hash    *json.Encoder
}

func (a *groupCheck) check(ctx context.Context, tx *gorm.DB, s *Store, g Group, dir string, objects map[string]verifiedObject) error {
	a.hash.Encode(g)
	if m := a.legacy; m.ID != "" {
		if m.Ended && !g.Ended || m.Messages == 0 && !a.matchesPrefix() || !auditLegacyMember(g.OwnerID) {
			return errors.New("invalid imported group")
		}
		a.Key, a.Format = m.Key, m.Format
		a.hash.Encode(m)
	}
	if err := a.checkMembers(tx, s, g); err != nil {
		return err
	}
	if err := a.checkMessages(ctx, tx, s, dir, objects); err != nil {
		return err
	}
	if err := a.checkFiles(tx); err != nil {
		return err
	}
	if err := a.checkSummary(tx, s); err != nil {
		return err
	}
	return a.checkKnowledge(tx, s)
}

func (a *groupCheck) matchesPrefix() bool {
	m := a.legacy
	return m.FirstID == a.FirstID && m.LastID == a.LastID && m.Receipts == a.Receipts && m.Files == a.Files && m.Bytes == a.Bytes
}

// The old server did not persist every membership. Never infer an identity
// from a display name or turn such a reference into an active membership.
func auditLegacyMember(id string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return len(id) == 43 && err == nil && len(raw) == sha256.Size
}

func (a *groupCheck) checkMembers(tx *gorm.DB, s *Store, g Group) error {
	var rows []membership
	if tx.Where("group_id = ?", a.ID).Order("member_id").Find(&rows).Error != nil {
		return errors.New("cannot read members")
	}
	for _, r := range rows {
		name, err := s.seal.Open(nil, nil, r.Name, []byte("member/"+a.ID+"/"+r.MemberID))
		if err != nil || r.MemberID == "" || !ValidName(string(name)) || NormalizeName(string(name)) != string(name) {
			return errors.New("invalid membership")
		}
		a.hash.Encode([2]string{r.MemberID, string(name)})
		a.members[r.MemberID] = true
		a.Members++
	}
	if !a.members[g.OwnerID] && a.Key == "" {
		return errors.New("invalid group owner")
	}
	var ids []string
	if tx.Model(&knowledgeMaintainer{}).Where("group_id = ?", a.ID).Order("member_id").Pluck("member_id", &ids).Error != nil {
		return errors.New("cannot read maintainers")
	}
	for _, id := range ids {
		if id == g.OwnerID || !a.members[id] && (a.Key == "" || !auditLegacyMember(id)) {
			return errors.New("invalid maintainer")
		}
	}
	a.Maintainers = int64(len(ids))
	return a.hash.Encode(ids)
}

// Stream messages once. Retain only identity, position and attachment
// metadata for cross-checks so the full text history need not fit in memory.
func (a *groupCheck) checkMessages(ctx context.Context, tx *gorm.DB, s *Store, dir string, objects map[string]verifiedObject) error {
	// Resolve each historical parent in sequence order. The derived index must
	// describe exactly those replies; no other group or state may redirect one.
	links := make(map[int64]string)
	var index []discussionLink
	if err := tx.Where("group_id=?", a.ID).Find(&index).Error; err != nil {
		return err
	}
	for _, entry := range index {
		if entry.Root == "" || entry.Seq <= 0 || links[entry.Seq] != "" {
			return errors.New("invalid discussion index")
		}
		links[entry.Seq] = entry.Root
	}
	var replies int
	rows, err := tx.Model(&messageRow{}).Where("group_id = ?", a.ID).Order("seq").Rows()
	if err != nil {
		return errors.New("cannot read messages")
	}
	defer rows.Close()
	var lastLegacy int64
	for rows.Next() {
		var row messageRow
		if tx.ScanRows(rows, &row) != nil {
			return errors.New("invalid message row")
		}
		p, err := s.decode(row)
		if err != nil || row.ID == "" || a.seq[row.ID] != 0 || row.Seq != a.Messages+1 || p.ID != row.ID || p.Seq != row.Seq || p.TS <= 0 ||
			p.GroupID != a.ID || p.MemberID != row.MemberID || p.MemberID == "" || p.Role != row.Role || (p.Role != "human" && p.Role != "bot") ||
			(p.Text == "" && len(p.Files) == 0) || summaryLength(p.Text) > 4000 || len(p.Files) > 6 || len(p.Files) != len(p.Objects) {
			return fmt.Errorf("invalid message at position %d", a.Messages+1)
		}
		if p.Seq <= a.legacy.Messages {
			if row.LegacyCursor == nil || *row.LegacyCursor <= lastLegacy || !auditLegacyMember(p.MemberID) {
				return errors.New("invalid historical cursor")
			}
			lastLegacy = *row.LegacyCursor
		} else {
			if row.LegacyCursor != nil || !a.members[p.MemberID] || !requestPattern.MatchString(p.RequestID) {
				return errors.New("invalid sender or request ID")
			}
		}
		if (row.RequestID == nil) != (p.RequestID == "") || row.RequestID != nil && (*row.RequestID != p.RequestID || !requestPattern.MatchString(*row.RequestID)) {
			return errors.New("invalid message receipt")
		}
		if row.RequestID != nil {
			a.Receipts++
		}
		if p.ReplyTo != "" {
			parent := a.seq[p.ReplyTo]
			if parent == 0 {
				return errors.New("invalid reply reference")
			}
			root := links[parent]
			if root == "" {
				root = p.ReplyTo
			}
			if links[p.Seq] != root || p.DiscussionID != "" && p.DiscussionID != root {
				return errors.New("invalid discussion reference")
			}
			replies++
		} else if links[p.Seq] != "" || p.DiscussionID != "" {
			return errors.New("unexpected discussion reference")
		}
		if p.DiscussionState != "" && p.DiscussionState != "ended" && p.DiscussionState != "paused" {
			return errors.New("invalid discussion state")
		}
		remaining := 50 << 20
		for i, f := range p.Files {
			token := p.Objects[i]
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if f.ID == "" || f.Name == "" || f.Size < 0 || f.Size > remaining {
				return fmt.Errorf("invalid attachment at message %d, file %d", p.Seq, i+1)
			}
			remaining -= f.Size
			current := verifiedObject{f.Digest, f.Size}
			if prev, ok := objects[token]; ok {
				if s.legacyObjects || prev != current {
					return errors.New("conflicting shared attachment")
				}
			} else {
				if !s.checkObject(dir, token, f) {
					return fmt.Errorf("invalid attachment at message %d, file %d", p.Seq, i+1)
				}
				objects[token] = current
			}
			if prior, ok := a.files[f.ID]; ok {
				if row.LegacyCursor == nil || prior.file != f || prior.message == p.ID {
					return errors.New("conflicting attachment ID")
				}
			} else {
				a.files[f.ID] = auditFile{f, p.ID}
				a.Files++
				a.Bytes += int64(f.Size)
			}
		}
		if a.Messages == 0 {
			a.FirstID = p.ID
		}
		a.LastID = p.ID
		a.seq[p.ID] = p.Seq
		a.Messages++
		if a.Messages == a.legacy.Messages && !a.matchesPrefix() {
			return errors.New("legacy history mismatch")
		}
		if a.hash.Encode(p.Message) != nil {
			return errors.New("invalid message metadata")
		}
		a.hash.Encode(row.LegacyCursor)
	}
	if rows.Err() != nil || a.Messages < a.legacy.Messages || len(links) != replies {
		return errors.New("message scan failed")
	}
	var controls []Discussion
	if err := tx.Where("group_id=?", a.ID).Order("root").Find(&controls).Error; err != nil {
		return err
	}
	for _, d := range controls {
		seq := a.seq[d.Root]
		if seq == 0 || links[seq] != "" || d.Through < seq || d.Through > a.Messages || (d.State != "active" && d.State != "paused" && d.State != "ended") {
			return errors.New("invalid discussion control")
		}
		if err := a.hash.Encode([]any{d.Root, d.State, d.Through}); err != nil {
			return err
		}
	}
	return nil
}

type verifiedObject struct {
	digest string
	size   int
}

func (s *Store) checkObjectIndex(tx *gorm.DB, objects map[string]verifiedObject) error {
	rows, err := tx.Model(&objectRow{}).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var row objectRow
		if err = tx.ScanRows(rows, &row); err != nil {
			return err
		}
		ref, ok := objects[row.Token]
		if !ok || s.objectTag(ref.digest) != row.Tag {
			return errors.New("attachment index mismatch")
		}
		n++
	}
	if n != len(objects) {
		return errors.New("missing shared attachment")
	}
	return rows.Err()
}

var objectName = regexp.MustCompile("^[A-Z2-7]{26}$")

func (s *Store) checkObject(dir, token string, f File) bool {
	if !objectName.MatchString(token) || f.Size < 0 || f.Size > 50<<20 {
		return false
	}
	path := filepath.Join(dir, token)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() != int64(f.Size+s.seal.Overhead()) {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	data, err := s.seal.Open(raw[:0], nil, raw, []byte("file/"+token))
	if err != nil || len(data) != f.Size {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == f.Digest
}

func (a *groupCheck) checkFiles(tx *gorm.DB) error {
	var rows []fileRow
	if tx.Where("group_id = ?", a.ID).Order("id").Find(&rows).Error != nil {
		return errors.New("cannot read attachment index")
	}
	var n int64
	for _, r := range rows {
		if r.RetryOf == "" {
			f, ok := a.files[r.ID]
			if !ok || f.message != r.MessageID || int64(f.file.Size) != r.Size {
				return errors.New("invalid attachment index")
			}
			n++
		} else {
			f, ok := a.files[r.RetryOf]
			if r.ID == "" || !ok || f.message != r.MessageID || r.Size != 0 {
				return errors.New("invalid retry attachment")
			}
		}
		a.hash.Encode(r)
	}
	if n != a.Files {
		return errors.New("missing attachment index")
	}
	return nil
}
