package share

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

//go:embed instruction.md
var instruction string

type Instruction struct {
	home string
	text []byte
}

func NewInstruction(home, exe, dir string) *Instruction {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	command := "& " + quote(exe)
	if dir != "" {
		command += " --data " + quote(dir)
	}
	body := strings.ReplaceAll(instruction, "{{command}}", command)
	return &Instruction{home: home, text: []byte(fmt.Sprintf("%s\n<!-- tongpin-generated-v1 %x -->\n", body, sha256.Sum256([]byte(body))))}
}

func generated(text []byte) bool {
	i := bytes.LastIndex(text, []byte("\n<!-- tongpin-generated-v1 "))
	return i >= 0 && string(text[i:]) == fmt.Sprintf("\n<!-- tongpin-generated-v1 %x -->\n", sha256.Sum256(text[:i]))
}

var instructionConflict = errors.New("无法注册主动分享指令，请核对当前用户的 .agents/skills/tongpin-send。群内点名仍可用。")

func (i *Instruction) file(create bool) (string, []byte, error) {
	path := i.home
	if !filepath.IsAbs(path) {
		return "", nil, instructionConflict
	}
	for _, part := range []string{".agents", "skills", "tongpin-send"} {
		path = filepath.Join(path, part)
		if create {
			if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
				return "", nil, instructionConflict
			}
		}
		st, err := os.Lstat(path)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", nil, instructionConflict
		}
	}
	path = filepath.Join(path, "SKILL.md")
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return path, nil, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 32768 {
		return "", nil, instructionConflict
	}
	f, err := os.Open(path)
	if err != nil {
		return "", nil, instructionConflict
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 32769))
	if err != nil || !generated(raw) {
		return "", nil, instructionConflict
	}
	return path, raw, nil
}

// Never replace a user's instructions. Replace only an intact generated
// template. Another installation can take ownership during an upgrade.
func (i *Instruction) Install() error {
	path, old, err := i.file(true)
	if err != nil || bytes.Equal(old, i.text) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "instruction-*.tmp")
	if err != nil {
		return instructionConflict
	}
	defer os.Remove(f.Name())
	_, err = f.Write(i.text)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return instructionConflict
	}
	_, current, err := i.file(false)
	if err != nil || !bytes.Equal(old, current) || os.Rename(f.Name(), path) != nil {
		return instructionConflict
	}
	return nil
}

func (i *Instruction) Remove() {
	path, old, err := i.file(false)
	if err == nil && bytes.Equal(old, i.text) && os.Remove(path) == nil {
		_ = os.Remove(filepath.Dir(path))
	}
}
