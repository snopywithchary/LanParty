package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"gorm.io/gorm"
	"tongpin.local/lan/internal/protocol"
)

var (
	requestPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{16,64}$")
	ErrConflict    = errors.New("request ID already used for another message")
	ErrInvalid     = errors.New("invalid message")
	ErrMissing     = errors.New("message not found")
)

type Sender struct{ GroupID, MemberID, Role string }

type Attachment struct {
	ID   string
	Name string
	Type string
	Data []byte
}

type Input struct {
	AssistantID string
	Sender
	RequestID         string
	From              string
	By                string
	Text              string
	ReplyTo           string
	Files             []Attachment
	Assistants        json.RawMessage
	BotVersion        string
	AssistantVersions map[string]string
}

type File struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

type Message struct {
	DiscussionID    string `json:",omitempty"`
	DiscussionState string `json:",omitempty"`
	AssistantID     string `json:",omitempty"`
	Sender
	ID, RequestID           string
	Seq, TS                 int64
	From, By, Text, ReplyTo string
	Files                   []File
	Assistants              json.RawMessage `json:",omitempty"`
	// Private binding identities stay inside the encrypted payload. Public
	// history and context project only the assistant cards above.
	BotVersion        string            `json:",omitempty"`
	AssistantVersions map[string]string `json:",omitempty"`
}

// Disk names never appear in the returned message or come from a user.
type payload struct {
	Message
	Objects []string
}

func (r messageRow) label() []byte {
	v, _ := json.Marshal([]any{"message", r.GroupID, r.Seq, r.ID, r.MemberID, r.Role, r.RequestID, r.LegacyCursor})
	return v
}

func (s *Store) decode(row messageRow) (payload, error) {
	var p payload
	b, err := s.seal.Open(nil, nil, row.Payload, row.label())
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(b, &p)
	return p, err
}

func (s *Store) receipt(tx *gorm.DB, who Sender, requestID string) (Message, error) {
	var row messageRow
	err := tx.Where("group_id = ? AND member_id = ? AND role = ? AND request_id = ?", who.GroupID, who.MemberID, who.Role, requestID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Message{}, ErrMissing
	}
	if err != nil {
		return Message{}, err
	}
	return s.readMessage(tx, row)
}

func (s *Store) Receipt(ctx context.Context, who Sender, requestID string) (Message, error) {
	return s.receipt(s.db.WithContext(ctx), who, requestID)
}

func (s *Store) History(ctx context.Context, group string, after int64) ([]Message, error) {
	var rows []messageRow
	err := s.db.WithContext(ctx).Where("group_id = ? AND seq > ?", group, after).Order("seq").Limit(100).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return s.decodeRows(s.db.WithContext(ctx), rows)
}

func describe(in Input) ([]File, error) {
	if in.GroupID == "" || in.MemberID == "" || (in.Role != "human" && in.Role != "bot") || len(in.Files) > 6 || !utf8.ValidString(in.Text) {
		return nil, ErrInvalid
	}
	if in.Text == "" && len(in.Files) == 0 || len(in.Text) > 16000 || len(utf16.Encode([]rune(in.Text))) > 4000 {
		return nil, ErrInvalid
	}
	seen := map[string]bool{}
	remaining := 50 << 20
	var files []File
	for _, f := range in.Files {
		if f.ID == "" || seen[f.ID] || f.Name == "" || len(f.Data) > remaining {
			return nil, ErrInvalid
		}
		seen[f.ID] = true
		remaining -= len(f.Data)
		digest := sha256.Sum256(f.Data)
		files = append(files, File{ID: f.ID, Name: f.Name, Type: f.Type, Size: len(f.Data), Digest: hex.EncodeToString(digest[:])})
	}
	return files, nil
}

func sameFile(a, b File) bool {
	// Upload IDs change when a client prepares the same bytes again.
	return a.Name == b.Name && a.Digest == b.Digest && a.Size == b.Size
}

func (s *Store) Send(ctx context.Context, in Input) (Message, error) {
	in.Text = strings.TrimSpace(in.Text)
	if !requestPattern.MatchString(in.RequestID) {
		return Message{}, ErrInvalid
	}
	files, err := describe(in)
	if err != nil {
		return Message{}, err
	}

	lookup := func(db *gorm.DB) (Message, error) {
		prev, err := s.receipt(db, in.Sender, in.RequestID)
		if err == nil && (prev.AssistantID != in.AssistantID || prev.BotVersion != in.BotVersion || prev.Text != in.Text || prev.ReplyTo != in.ReplyTo || !slices.EqualFunc(prev.Files, files, sameFile)) {
			return Message{}, ErrConflict
		}
		if err == nil {
			err = rememberUploads(db, prev, files)
		}
		return prev, err
	}

	db := s.db.WithContext(ctx)
	// Avoid writing copies on retry. Another connection may win while we
	// prepare files, so repeat the lookup under the SQLite write lock.
	if len(files) > 0 {
		if prev, err := lookup(db); !errors.Is(err, ErrMissing) {
			return prev, err
		}
	}
	objects := s.newBatch()
	defer objects.discard()
	if err = objects.stage(ctx, in, files); err != nil {
		return Message{}, err
	}
	p := newPayload(in, files)
	var result Message
	err = db.Transaction(func(tx *gorm.DB) error {
		prev, err := lookup(tx)
		if !errors.Is(err, ErrMissing) {
			result = prev
			return err
		}
		seq, err := latestSeq(tx, in.GroupID)
		if err != nil {
			return err
		}
		if err = objects.bind(tx, &p); err != nil {
			return err
		}
		p.ID, p.TS, p.Seq = rand.Text(), time.Now().UnixMilli(), seq+1
		if err = s.linkDiscussion(tx, &p.Message); err != nil {
			return err
		}
		if err = s.insert(tx, p); err != nil {
			return err
		}
		objects.keep()
		result = p.Message
		return nil
	})
	if err != nil {
		return Message{}, err
	}
	return result, nil
}

func newPayload(in Input, files []File) payload {
	return payload{Message: Message{
		Sender: in.Sender, RequestID: in.RequestID, Text: in.Text, ReplyTo: in.ReplyTo,
		From: in.From, By: in.By, Files: files, Assistants: in.Assistants,
		AssistantID: in.AssistantID, BotVersion: in.BotVersion, AssistantVersions: in.AssistantVersions,
	}}
}

func (s *Store) insert(tx *gorm.DB, p payload) error {
	if p.ReplyTo != "" && p.DiscussionID == "" {
		if err := s.indexPastReply(tx, p.Message); err != nil {
			return err
		}
	}
	row := messageRow{
		GroupID: p.GroupID, MemberID: p.MemberID, Role: p.Role,
		Seq: p.Seq, ID: p.ID,
	}
	if p.RequestID != "" {
		row.RequestID = &p.RequestID
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	row.Payload = s.seal.Seal(nil, nil, raw, row.label())
	if err := tx.Create(&row).Error; err != nil {
		return err
	}
	return s.registerFiles(tx, p.Message, false)
}

func (s *Store) ReadFile(ctx context.Context, group, id, fileID string) ([]byte, error) {
	a, err := s.attachment(ctx, group, id, fileID, "")
	return a.Data, err
}

func (m Message) UID() string {
	if m.Role == "bot" && m.MemberID != "" {
		return protocol.AssistantUID(m.MemberID, m.AssistantID)
	}
	return m.MemberID
}

func AssistantUploadOwner(uid, id, version string) string {
	if id != "" {
		uid = protocol.AssistantUID(uid, id)
	}
	return UploadOwner(uid, version)
}

// UploadOwner separates staged uploads and retries by member and binding.
func UploadOwner(uid, version string) string {
	if version == "" {
		return uid
	}
	return uid + "/bot/" + version
}

func (s *Store) attachment(ctx context.Context, group, id, fileID, owner string) (Attachment, error) {
	var row messageRow
	err := s.db.WithContext(ctx).Where("group_id = ? AND id = ?", group, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Attachment{}, ErrMissing
	}
	if err != nil {
		return Attachment{}, err
	}
	p, err := s.decode(row)
	if err != nil {
		return Attachment{}, err
	}
	if owner != "" && AssistantUploadOwner(p.MemberID, p.AssistantID, p.BotVersion) != owner {
		return Attachment{}, ErrMissing
	}
	for i, f := range p.Files {
		if f.ID != fileID {
			continue
		}
		if i >= len(p.Objects) {
			return Attachment{}, ErrMissing
		}
		token := p.Objects[i]
		raw, err := os.ReadFile(filepath.Join(s.files, token))
		if err != nil {
			return Attachment{}, err
		}
		data, err := s.seal.Open(nil, nil, raw, []byte("file/"+token))
		if err != nil {
			return Attachment{}, err
		}
		return Attachment{ID: f.ID, Name: f.Name, Type: f.Type, Data: data}, nil
	}
	return Attachment{}, ErrMissing
}
