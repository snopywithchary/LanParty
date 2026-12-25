package share

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestInstructionOwnership(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, ".agents", "skills", "tongpin-send", "SKILL.md")
	exe := filepath.Join(dir, "桌面's", "Tongpin.exe")
	reg := NewInstruction(dir, exe, dir)
	if err := reg.Install(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(file)
	if err != nil || !bytes.Contains(original, []byte("桌面''s")) || !bytes.Contains(original, []byte("--data")) || !bytes.Contains(original, []byte("--tongpin-plan")) {
		t.Fatal("temporary profile points to the wrong client")
	}
	reg2 := NewInstruction(dir, filepath.Join(dir, "升级", "Tongpin.exe"), dir)
	if err = reg2.Install(); err != nil {
		t.Fatal(err)
	}
	reg.Remove()
	current, err := os.ReadFile(file)
	if err != nil || bytes.Equal(current, original) {
		t.Fatal("older process removed a replacement")
	}
	if err = os.WriteFile(file, []byte("user maintained"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = reg.Install(); err == nil {
		t.Fatal("custom skill overwritten")
	}
	reg2.Remove()
	if text, err := os.ReadFile(file); err != nil || string(text) != "user maintained" {
		t.Fatal("custom skill changed")
	}
	if err = os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err = reg.Install(); err != nil {
		t.Fatal(err)
	}
	reg.Remove()
	if _, err = os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("generated instructions survived disable")
	}
}
