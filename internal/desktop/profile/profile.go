// Package profile stores the desktop's local group identities and checkpoints.
package profile

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/protection"
)

const (
	version        = 1
	dataFile       = "profiles.dat"
	maxProfileSize = 16 << 20
)

type Account struct {
	Key, Origin, ServerID, RoomID, Name string
	Secret                              string `json:"-"`
	MemberID, Title, Draft              string
	Cursor                              int64
	Unread                              int
	Mention, Left, Muted                bool
}

type State struct {
	Device, Current string
	Accounts        []Account
	Silent, Preview bool
	SummaryEnabled  bool
	Warnings        []string
}

type Store struct {
	dir string
	mu  sync.Mutex
}

func Open(dir string) *Store { return &Store{dir: dir} }

// The first line and each subsequent account are protected separately. The
// batch ties them to one save, so an older line cannot undo a later leave.
type header struct {
	Version                int
	Batch, Device, Current string
	Silent, Preview        bool
	SummaryEnabled         bool
	Count                  int
}
type record struct {
	Batch, Secret string
	Account       Account
}

var (
	keyPattern  = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	roomPattern = regexp.MustCompile(`^[0-9]{10}$`)
	errInvalid  = errors.New("本机群身份或检查点无效")
	errRead     = errors.New("当前用户无法读取本机身份，请检查文件及 Windows 账户")
	errProtect  = errors.New("无法使用 Windows 账户保护本机身份，本次更改仅在本次运行有效")
)

func (a Account) valid() bool {
	uid, err := client.MemberID(a.Secret)
	return err == nil && uid == a.MemberID && keyPattern.MatchString(a.Key) &&
		keyPattern.MatchString(a.ServerID) && roomPattern.MatchString(a.RoomID) &&
		client.ValidateOrigin(a.Origin) == nil && strings.TrimSpace(a.Name) != "" &&
		a.Cursor >= 0 && a.Unread >= 0
}

func (a Account) duplicates(accounts []Account) bool {
	for _, existing := range accounts {
		if existing.Key == a.Key || (existing.ServerID == a.ServerID && existing.RoomID == a.RoomID) {
			return true
		}
	}
	return false
}

func (s State) currentKey() string {
	var first string
	for _, account := range s.Accounts {
		if account.Left {
			continue
		}
		if account.Key == s.Current {
			return account.Key
		}
		if first == "" {
			first = account.Key
		}
	}
	return first
}

func readFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxProfileSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || len(raw) > maxProfileSize {
		return nil, errRead
	}
	return raw, nil
}

func encodeLine(buf *bytes.Buffer, val any) error {
	data, err := json.Marshal(val)
	if err != nil {
		return errInvalid
	}
	defer clear(data)
	sealed, err := protection.Seal(data)
	if err != nil {
		return errProtect
	}
	if buf.Len()+base64.RawStdEncoding.EncodedLen(len(sealed))+1 > maxProfileSize {
		return errors.New("本机群存档过大，本次更改仅在本次运行有效")
	}
	buf.WriteString(base64.RawStdEncoding.EncodeToString(sealed))
	buf.WriteByte('\n')
	return nil
}

func decodeLine(line []byte, dest any) bool {
	sealed, err := base64.RawStdEncoding.Strict().DecodeString(string(line))
	if err != nil {
		return false
	}
	data, err := protection.Open(sealed)
	if err != nil {
		return false
	}
	defer clear(data)
	return json.Unmarshal(data, dest) == nil
}

func readHeader(raw []byte) (header, []byte, error) {
	var h header
	first, rest, _ := bytes.Cut(raw, []byte("\n"))
	if !decodeLine(first, &h) {
		return h, nil, errRead
	}
	if h.Version != version {
		return h, nil, errors.New("不支持此版本的本机身份文件")
	}
	if h.Device == "" || h.Batch == "" || h.Count < 0 {
		return h, nil, errRead
	}
	return h, rest, nil
}

func decodeState(raw []byte) (State, error) {
	h, rest, err := readHeader(raw)
	if err != nil {
		return State{}, err
	}
	state := State{Device: h.Device, Current: h.Current, Silent: h.Silent, Preview: h.Preview, SummaryEnabled: h.SummaryEnabled, Accounts: []Account{}}
	for len(rest) > 0 && len(state.Accounts) < h.Count {
		var line []byte
		line, rest, _ = bytes.Cut(rest, []byte("\n"))
		var r record
		if !decodeLine(line, &r) || r.Batch != h.Batch {
			continue
		}
		a := r.Account
		a.Secret = r.Secret
		if !a.valid() || a.duplicates(state.Accounts) {
			continue
		}
		state.Accounts = append(state.Accounts, a)
	}
	state.Current = state.currentKey()
	if n := h.Count - len(state.Accounts); n > 0 {
		state.Warnings = []string{fmt.Sprintf("有 %d 个群的本机身份无法恢复，已跳过。", n)}
	}
	return state, nil
}

func (s *Store) Load() (State, error) {
	raw, err := readFile(filepath.Join(s.dir, dataFile))
	if errors.Is(err, os.ErrNotExist) {
		return State{Device: rand.Text(), Accounts: []Account{}}, nil
	}
	if err != nil {
		return State{}, err
	}
	return decodeState(raw)
}

// Save reads back and verifies the encrypted temporary file before publishing
// it. The old checkpoint stays usable if writing or protection fails.
func (s *Store) Save(state State) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if state.Device == "" {
		return errInvalid
	}
	path := filepath.Join(s.dir, dataFile)
	if raw, err := readFile(path); err == nil {
		if _, _, err = readHeader(raw); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	var buf bytes.Buffer
	h := header{
		Version: version, Batch: rand.Text(), Count: len(state.Accounts),
		Device: state.Device, Current: state.currentKey(), Silent: state.Silent, Preview: state.Preview, SummaryEnabled: state.SummaryEnabled,
	}
	if err := encodeLine(&buf, h); err != nil {
		return err
	}
	for i, a := range state.Accounts {
		if !a.valid() || a.duplicates(state.Accounts[:i]) {
			return errInvalid
		}
		if err := encodeLine(&buf, record{h.Batch, a.Secret, a}); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, dataFile+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(buf.Bytes())
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}

	raw, err := readFile(tmp)
	if err != nil {
		return err
	}
	got, err := decodeState(raw)
	if err != nil || !bytes.Equal(buf.Bytes(), raw) || got.Device != h.Device || got.Current != h.Current ||
		got.Silent != h.Silent || got.Preview != h.Preview || got.SummaryEnabled != h.SummaryEnabled || !slices.Equal(state.Accounts, got.Accounts) {
		return errors.New("本机存档回读校验失败，已保留原存档")
	}
	return replaceCheckpoint(tmp, path)
}
