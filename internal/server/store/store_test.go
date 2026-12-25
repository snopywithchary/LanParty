package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var testKey = bytes.Repeat([]byte{0x31}, 32)

func openTest(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, testKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func sample() Input {
	return Input{Sender: Sender{"1234567890", "user-A", "bot"}, From: "项目助手", RequestID: "wake-1234567890123456", Text: "项目验收记录", Files: []Attachment{{ID: "v1", Name: "报告.txt", Data: []byte("受保护的附件内容")}}}
}

func TestConcurrentSendAndReceipt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "工作区 A")
	a, b := openTest(t, dir), openTest(t, dir)
	ctx := t.Context()
	in := sample()
	type outcome struct {
		m   Message
		err error
	}
	results := make(chan outcome, 2)
	ready := make(chan struct{})
	for _, s := range []*Store{a, b} {
		go func() { <-ready; m, err := s.Send(ctx, in); results <- outcome{m, err} }()
	}
	close(ready)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.m.ID == "" || first.m.ID != second.m.ID || first.m.Seq != 1 {
		t.Fatalf("send results: %+v %+v", first, second)
	}
	retry := in
	retry.Files = []Attachment{{ID: "new-upload", Name: in.Files[0].Name, Data: in.Files[0].Data}}
	if got, err := a.Send(ctx, retry); err != nil || got.ID != first.m.ID || got.Files[0].ID != "v1" {
		t.Fatalf("retry %+v %v", got, err)
	}
	for _, change := range []func(*Input){
		func(v *Input) { v.Text += "修改" },
		func(v *Input) { v.ReplyTo = first.m.ID },
		func(v *Input) { v.Files = nil },
		func(v *Input) { v.Files[0].Data = []byte("替换的附件内容") },
		func(v *Input) { v.Files[0].Name = "另一份.txt" },
	} {
		v := sample()
		change(&v)
		if _, err := b.Send(ctx, v); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected conflict, got %v", err)
		}
	}
	got, err := a.Receipt(ctx, in.Sender, in.RequestID)
	if err != nil || got.ID != first.m.ID || got.Text != in.Text {
		t.Fatalf("lost receipt: %+v %v", got, err)
	}
	data, err := b.ReadFile(ctx, in.GroupID, got.ID, "v1")
	if err != nil || !bytes.Equal(data, in.Files[0].Data) {
		t.Fatal("lost attachment", err)
	}
	if _, err = b.ReadFile(ctx, "other", got.ID, "v1"); !errors.Is(err, ErrMissing) {
		t.Fatal("cross-group file", err)
	}
	paths, err := os.ReadDir(a.files)
	if err != nil || len(paths) != 1 {
		t.Fatal("unexpected files", paths, err)
	}
	for _, path := range []string{
		filepath.Join(dir, "tongpin.db"),
		filepath.Join(dir, "tongpin.db-wal"),
		filepath.Join(a.files, paths[0].Name()),
	} {
		raw, err := os.ReadFile(path)
		if err != nil || bytes.Contains(raw, []byte(in.Text)) || bytes.Contains(raw, in.Files[0].Data) || bytes.Contains(raw, []byte(in.Files[0].Name)) {
			t.Fatal("unexpected plaintext or read error", err)
		}
	}
	if other, err := Open(dir, make([]byte, 32)); err == nil {
		other.Close()
		t.Fatal("accepted unrelated key")
	}
}

func TestScopedOrderingAndRollback(t *testing.T) {
	s := openTest(t, t.TempDir())
	ctx := t.Context()
	in := sample()
	in.Files = nil
	for i, sender := range []Sender{in.Sender, {in.GroupID, "user-A", "human"}, {in.GroupID, "user-B", "bot"}, {"2222222222", "user-A", "bot"}} {
		v := in
		v.Sender = sender
		m, err := s.Send(ctx, v)
		if err != nil || m.Seq != int64(i%3+1) {
			t.Fatalf("%+v %v", m, err)
		}
		if i == 3 {
			in.ReplyTo = m.ID
			in.RequestID = "other-123456789012"
			if _, err = s.Send(ctx, in); !errors.Is(err, ErrMissing) {
				t.Fatal("cross-group quote", err)
			}
		}
	}
	history, err := s.History(ctx, in.GroupID, 1)
	if err != nil || len(history) != 2 || history[0].Seq != 2 || history[1].Seq != 3 {
		t.Fatal(history, err)
	}
	in.ReplyTo = history[0].ID
	in.Text = strings.Repeat("😀", 2000) + "a"
	if _, err = s.Send(ctx, in); !errors.Is(err, ErrInvalid) {
		t.Fatal("UTF-16 length", err)
	}
	in.Text = strings.Repeat("😀", 2000)
	m, err := s.Send(ctx, in)
	if err != nil || m.Seq != 4 || m.ReplyTo != in.ReplyTo {
		t.Fatal("sequence or quote", err)
	}
}

func TestFailedPublicationAndAttachmentOrder(t *testing.T) {
	s := openTest(t, t.TempDir())
	ctx := t.Context()
	in := sample()
	in.Files = append(in.Files, Attachment{ID: "v2", Name: "报告.txt", Data: []byte("第二版")})
	in.ReplyTo = "missing"
	if _, err := s.Send(ctx, in); !errors.Is(err, ErrMissing) {
		t.Fatal("missing parent", err)
	}
	if _, err := s.Receipt(ctx, in.Sender, in.RequestID); !errors.Is(err, ErrMissing) {
		t.Fatal("unexpected receipt", err)
	}
	if paths, err := os.ReadDir(s.files); err != nil || len(paths) != 0 {
		t.Fatal("leaked staged files", err)
	}
	in.ReplyTo = ""
	posted, err := s.Send(ctx, in)
	if err != nil || posted.Seq != 1 {
		t.Fatal("failed send consumed sequence", err)
	}
	in.Files[0], in.Files[1] = in.Files[1], in.Files[0]
	if _, err = s.Send(ctx, in); !errors.Is(err, ErrConflict) {
		t.Fatal("reordered files should conflict", err)
	}
}

func TestConcurrentSequenceAndCatchup(t *testing.T) {
	dir := t.TempDir()
	a, b := openTest(t, dir), openTest(t, dir)
	ctx := t.Context()
	in := sample()
	in.Files = nil
	const count = 102
	done := make(chan error, 2)
	for n, s := range []*Store{a, b} {
		go func() {
			v := in
			for i := n; i < count; i += 2 {
				v.RequestID = fmt.Sprintf("send-%016d", i)
				if _, err := s.Send(ctx, v); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	var cursor int64
	seen := map[string]bool{}
	for _, size := range []int{100, 2, 0} {
		batch, err := a.History(ctx, in.GroupID, cursor)
		if err != nil || len(batch) != size {
			t.Fatalf("got %d messages after %d: %v", len(batch), cursor, err)
		}
		for _, m := range batch {
			if m.Seq != cursor+1 || seen[m.ID] {
				t.Fatalf("duplicate or gap at %d", m.Seq)
			}
			seen[m.ID] = true
			cursor = m.Seq
		}
	}
}

func TestCrashAfterCommit(t *testing.T) {
	if dir := os.Getenv("TONGPIN_TEST_CHILD_STORE"); dir != "" {
		s := openTest(t, dir)
		m, err := s.Send(context.Background(), sample())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Print(m.ID)
		os.Exit(17) // no Close and no opportunity to send a network acknowledgement
	}
	dir := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^TestCrashAfterCommit$")
	child.Env = append(os.Environ(), "TONGPIN_TEST_CHILD_STORE="+dir)
	child.Stderr = os.Stderr
	output, err := child.Output()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 17 {
		t.Fatalf("%v: %s", err, output)
	}
	s := openTest(t, dir)
	in := sample()
	m, err := s.Receipt(t.Context(), in.Sender, in.RequestID)
	if err != nil || m.ID != string(output) {
		t.Fatalf("wrong receipt after crash: %+v %v %s", m, err, output)
	}
	retry, err := s.Send(t.Context(), in)
	if err != nil || retry.ID != m.ID {
		t.Fatal("duplicate after crash", err)
	}
	data, err := s.ReadFile(t.Context(), in.GroupID, m.ID, "v1")
	if err != nil || !bytes.Equal(data, in.Files[0].Data) {
		t.Fatal("lost file", err)
	}
}
