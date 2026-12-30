package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run the test binary beside the unpacked acp directory. No model call or
// real account is needed. Only a native Codex CLI is exposed on PATH.
func TestBundledDiscovery(t *testing.T) {
	if os.Getenv("TP_TEST_BUNDLED_ACP") != "1" {
		t.Skip("requires unpacked desktop package")
	}
	exe := os.Getenv("TP_TEST_CODEX_BIN")
	if !filepath.IsAbs(exe) {
		t.Fatal("missing fixture Codex")
	}
	home := t.TempDir()
	for _, key := range []string{"CODEX_HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA"} {
		t.Setenv(key, home)
	}
	t.Setenv("PATH", strings.Join([]string{filepath.Join(os.Getenv("SystemRoot"), "System32"), filepath.Dir(exe)}, string(os.PathListSeparator)))
	c := &Controller{}
	agent, err := c.agent(t.Context(), "", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if agent.ACP == nil || !agent.ACP.Bundled || !strings.EqualFold(filepath.Base(agent.Exe), "codex.exe") {
		t.Fatal("auto detection failed")
	}
	custom, err := c.agent(t.Context(), exe, "", t.TempDir())
	if err != nil || !strings.EqualFold(custom.Exe, exe) {
		t.Fatalf("manual override failed: %v", err)
	}
}
