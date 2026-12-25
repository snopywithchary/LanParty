package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditDiagnosticsHideLocalPaths(t *testing.T) {
	o := outcome{Action: "audit"}
	diagnostic := o.fail(errors.New("private/path/secret"))
	raw, err := json.Marshal(diagnostic)
	if err != nil || strings.Contains(string(raw), "secret") || diagnostic.OK || diagnostic.Issues[0].Code != "audit_failed" {
		t.Fatal("unexpected diagnostic", err)
	}
}

func TestOfflineCommandsRejectInvalidArguments(t *testing.T) {
	empty := t.TempDir()
	for _, args := range [][]string{{"backup", "--source", empty}, {"restore", "--source", empty}, {"inspect", "--source", empty}, {"import", "--source", empty, "--target", filepath.Join(empty, "new")}, {"verify", "--source", empty, "--target", empty}, {"audit", "--source", empty, "--owners", empty}, {"unknown", "--source", empty}} {
		result := execute(t.Context(), args)
		if result.OK || result.Issues[0].Code != "usage" {
			t.Fatal(args, result)
		}
	}
	if files, err := os.ReadDir(empty); err != nil || len(files) != 0 {
		t.Fatal("invalid commands modified source", err)
	}
}
