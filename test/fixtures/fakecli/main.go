// Command fakecli runs the synthetic ACP desktop fixture. No model or network.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"tongpin.local/lan/test/fixtures/acp"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	dir := filepath.Dir(exe)
	raw, err := os.ReadFile(filepath.Join(dir, "fixture.json"))
	var f acp.Fixture
	if len(os.Args) != 1 || err != nil || json.Unmarshal(raw, &f) != nil || f.Tag != "TongpinSmokeFixture-v1" || len(f.Sessions) == 0 {
		os.Exit(2)
	}
	acp.Run(dir, f)
}
