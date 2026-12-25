package profile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"tongpin.local/lan/internal/desktop/client"
	"tongpin.local/lan/internal/desktop/protection"
)

// LegacyAccount is safe to show in the explicit migration prompt.
type LegacyAccount struct {
	Key    string `json:"key"`
	Origin string `json:"origin"`
	RoomID string `json:"roomId"`
	Name   string `json:"name"`
	Title  string `json:"title"`
	Left   bool   `json:"left"`
}

// The former desktop encrypted the entire JSON document as one DPAPI blob.
// Decode accounts separately to isolate bad records. Never modify this file.
func (s *Store) legacyAccounts() ([]Account, error) {
	raw, err := readFile(filepath.Join(s.dir, "memberships.dat"))
	if errors.Is(err, os.ErrNotExist) {
		return []Account{}, nil
	}
	if err != nil {
		return nil, err
	}
	data, err := protection.Open(raw)
	if err != nil {
		return nil, errRead
	}
	defer clear(data)
	var old struct{ Accounts []json.RawMessage }
	if json.Unmarshal(data, &old) != nil || old.Accounts == nil {
		return nil, errRead
	}

	var accounts []Account
	counts := make(map[string]int)
	for _, entry := range old.Accounts {
		var a struct {
			Key, Address, RoomID, Name, Title, Secret string
			Left                                      bool
		}
		err := json.Unmarshal(entry, &a)
		counts[a.Key]++
		if err != nil || !keyPattern.MatchString(a.Key) || HostSource(a.Key) != "" || !roomPattern.MatchString(a.RoomID) || strings.TrimSpace(a.Name) == "" {
			continue
		}
		origin := "http://" + a.Address
		uid, err := client.MemberID(a.Secret)
		if err != nil || client.ValidateOrigin(origin) != nil {
			continue
		}
		accounts = append(accounts, Account{Key: a.Key, Origin: origin, RoomID: a.RoomID, Name: a.Name, Title: a.Title, Left: a.Left, Secret: a.Secret, MemberID: uid})
	}
	valid := accounts[:0]
	for _, a := range accounts {
		if counts[a.Key] == 1 {
			valid = append(valid, a)
		}
	}
	return valid, nil
}

// HostKey uses the same public source digest as an existing V2 group
// mapping. The local reference and recovery credentials never leave this PC.
func HostKey(ref string) string {
	if ref == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(ref))
	return "host-" + hex.EncodeToString(digest[:])
}

func HostSource(key string) string {
	source, ok := strings.CutPrefix(key, "host-")
	if !ok || len(source) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(source); err != nil {
		return ""
	}
	return source
}

func (s *Store) legacyHost() (Account, error) {
	raw, err := readFile(filepath.Join(s.dir, "codex-resume.dat"))
	if errors.Is(err, os.ErrNotExist) {
		return Account{}, nil
	}
	if err != nil {
		return Account{}, errRead
	}
	data, err := protection.Open(raw)
	if err != nil {
		return Account{}, errRead
	}
	defer clear(data)
	var old struct {
		V       int
		Title   string
		Account struct{ Op, Ref, Name, Secret string }
		Binding struct{ Remember bool }
	}
	if json.Unmarshal(data, &old) != nil || old.V != 1 {
		return Account{}, errRead
	}
	a := old.Account
	if a.Op != "host" || !old.Binding.Remember {
		return Account{}, nil
	}
	uid, err := client.MemberID(a.Secret)
	if err != nil || a.Ref == "" || strings.TrimSpace(a.Name) == "" {
		return Account{}, errRead
	}
	return Account{Key: HostKey(a.Ref), Name: a.Name, Title: old.Title, Secret: a.Secret, MemberID: uid}, nil
}

func (s *Store) Legacy() ([]LegacyAccount, error) {
	accounts, err := s.legacyAccounts()
	host, hostErr := s.legacyHost()
	if host.Key != "" {
		accounts = append(accounts, host)
	}
	result := make([]LegacyAccount, 0, len(accounts))
	for _, a := range accounts {
		result = append(result, LegacyAccount{Key: a.Key, Origin: a.Origin, RoomID: a.RoomID, Name: a.Name, Title: a.Title, Left: a.Left})
	}
	return result, errors.Join(err, hostErr)
}

// Migrate prepares an identity only after the caller has verified the server
// and obtained explicit confirmation. The old address has no server ID. The
// caller commits this account with Save only after joining the pinned peer.
func (s *Store) Migrate(state *State, key, origin, verifiedServerID, roomID string) (Account, error) {
	if state == nil || !roomPattern.MatchString(roomID) || !keyPattern.MatchString(verifiedServerID) || client.ValidateOrigin(origin) != nil {
		return Account{}, errInvalid
	}
	for _, a := range state.Accounts {
		if a.Origin == origin && a.ServerID != verifiedServerID {
			return Account{}, errors.New("此地址的服务身份已变更，请核对服务器")
		}
	}
	if HostSource(key) != "" {
		a, err := s.legacyHost()
		if err != nil || a.Key != key {
			return Account{}, errRead
		}
		a.Origin, a.RoomID, a.ServerID = origin, roomID, verifiedServerID
		if a.duplicates(state.Accounts) {
			return Account{}, errors.New("此群已保存本机身份，请从现有群中选择")
		}
		return a, nil
	}
	accounts, err := s.legacyAccounts()
	if err != nil {
		return Account{}, err
	}
	for _, a := range accounts {
		if a.Key != key || a.Origin != origin || a.RoomID != roomID {
			continue
		}
		a.ServerID = verifiedServerID
		if a.duplicates(state.Accounts) {
			return Account{}, errors.New("此群已保存本机身份，请从现有群中选择")
		}
		return a, nil
	}
	return Account{}, errors.New("旧群身份或服务器地址不匹配")
}
