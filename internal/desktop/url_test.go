package desktop

import (
	"encoding/json"
	"testing"
)

func TestExternalURLBoundary(t *testing.T) {
	opened := ""
	m := &Manager{hooks: Hooks{OpenURL: func(s string) error { opened = s; return nil }}}
	for _, s := range []string{"file:///local", "javascript:test", "https://user:pw@example.org", "//example.org", "http://", "https://host\\other"} {
		raw, _ := json.Marshal(map[string]string{"text": s})
		if _, err := m.execute("openURL", "", raw); err == nil || opened != "" {
			t.Fatal("unexpected open", s)
		}
	}
	for _, s := range []string{"https://example.org/path?q=1", "http://192.168.0.1:7799/"} {
		raw, _ := json.Marshal(map[string]string{"text": s})
		if _, err := m.execute("openURL", "", raw); err != nil || opened != s {
			t.Fatal("not opened", s, err)
		}
	}
}
