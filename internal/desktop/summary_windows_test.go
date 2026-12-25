package desktop

import (
	"encoding/json"
	"testing"
)

func TestSummaryConsentSurvivesRestartAndPause(t *testing.T) {
	dir := t.TempDir()
	for _, step := range []struct{ loaded, enable bool }{{false, true}, {true, false}, {false, false}} {
		m := New(dir, Hooks{})
		m.Start()
		status := func() bool {
			raw, _ := json.Marshal(command(t, m, "state", "", "{}").Value)
			var data struct{ Worker *struct{ Enabled bool } }
			if json.Unmarshal(raw, &data) != nil || data.Worker == nil {
				t.Fatal("no local summary status")
			}
			return data.Worker.Enabled
		}
		if status() != step.loaded {
			t.Fatal("consent changed on restart")
		}
		if step.enable != step.loaded {
			raw, _ := json.Marshal(map[string]bool{"enabled": step.enable})
			command(t, m, "summaryConsent", "", string(raw))
			if status() != step.enable {
				t.Fatal("consent ignored")
			}
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
