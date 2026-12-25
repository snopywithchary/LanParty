package binding

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"tongpin.local/lan/internal/desktop/profile"
)

func (s *Store) legacyPath(a profile.Account, dir string) string {
	if profile.HostSource(a.Key) != "" {
		dir = s.dir
	}
	return filepath.Join(dir, "codex-resume.dat")
}

// Legacy reads only the record matching this recovered local identity.
// Server-side ownership is verified before the new profile is attached.
func (s *Store) Legacy(a profile.Account) (*Config, error) {
	if a.Left {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read(a)
	if err != nil || doc != nil {
		return nil, err
	}
	dir, err := s.folder(a)
	if err != nil {
		return nil, err
	}
	raw, err := readProtected(s.legacyPath(a, dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errRead
	}
	defer clear(raw)
	var old struct {
		V       int
		Account struct{ Op, Ref, Name, Secret, Address, RoomID string }
		Binding struct {
			Name, Root, Exe, Thread, SessionMode, Project, Responsibility string
			Remember, AllMembers                                          bool
		}
		People  []Person
		Pending json.RawMessage
	}
	if json.Unmarshal(raw, &old) != nil || old.V != 1 || !old.Binding.Remember || old.People == nil ||
		!validName(old.Account.Name) || old.Account.Secret != a.Secret {
		return nil, errRead
	}
	if profile.HostSource(a.Key) != "" {
		if old.Account.Op != "host" || profile.HostKey(old.Account.Ref) != a.Key {
			return nil, errRead
		}
	} else if old.Account.Op != "join" || "http://"+old.Account.Address != a.Origin ||
		(old.Account.RoomID != "" && old.Account.RoomID != a.RoomID) {
		return nil, errRead
	} else if _, err = os.Stat(filepath.Join(s.dir, "memberships.dat")); err == nil {
		// The multigroup desktop stored the number only in memberships.dat.
		// A corrupt, unrelated single-host record must not mask a valid match.
		entries, _ := profile.Open(s.dir).Legacy()
		matched := false
		for _, entry := range entries {
			if entry.Key == a.Key && entry.Origin == a.Origin && entry.RoomID == a.RoomID && !entry.Left {
				matched = true
				break
			}
		}
		if !matched {
			return nil, errRead
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errRead
	}

	b := old.Binding
	// The old launcher stripped one pair of path quotes at launch.
	b.Exe = strings.TrimSpace(b.Exe)
	if len(b.Exe) > 1 && b.Exe[0] == '"' && b.Exe[len(b.Exe)-1] == '"' {
		b.Exe = b.Exe[1 : len(b.Exe)-1]
	}
	c := Config{
		Version: rand.Text(), Name: b.Name, Root: b.Root, Exe: b.Exe, Thread: b.Thread,
		Project: b.Project, Responsibility: b.Responsibility,
		AllMembers: b.AllMembers, People: old.People,
	}
	if len(old.Pending) != 0 && string(old.Pending) != "null" {
		v := &LegacyReview{Thread: b.Thread}
		var p struct{ ReplyTo, ClientID string }
		if json.Unmarshal(old.Pending, &p) == nil {
			if keyPattern.MatchString(p.ReplyTo) {
				v.ReplyTo = p.ReplyTo
			}
			if keyPattern.MatchString(p.ClientID) {
				v.ClientID = p.ClientID
			}
		}
		c.LegacyReview = v
	}
	switch b.SessionMode {
	case "managed":
		c.Mode, c.Managed = "managed", true
	case "", "fork":
		c.Mode, c.Source = "fork", b.Thread
	default:
		return nil, errRead
	}
	if c.Thread == "" || Validate(c) != nil {
		return nil, errRead
	}
	return &c, nil
}
