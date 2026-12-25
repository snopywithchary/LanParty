package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileIsolation(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "first")
	t.Setenv("TONGPIN_HOME", dir)
	initial, err := parseLaunch(nil)
	if err != nil {
		t.Fatal(err)
	}
	same, err := parseLaunch([]string{"--quit", "--data", strings.ToUpper(dir)})
	if err != nil || !same.quit || same.instanceID() != initial.instanceID() {
		t.Fatalf("same profile: %+v %v", same, err)
	}
	second, err := parseLaunch([]string{"--data", filepath.Join(root, "second")})
	if err != nil || second.instanceID() == initial.instanceID() {
		t.Fatalf("different profile: %+v %v", second, err)
	}
	if _, err := parseLaunch([]string{"--quit", "--data", filepath.Join(root, "missing")}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quit created a profile: %v", err)
	}
	if _, err := parseLaunch([]string{"unknown"}); err == nil {
		t.Fatal("unexpected positional parameter accepted")
	}
}
