package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tongpin.local/lan/internal/desktop/codex"
	"tongpin.local/lan/test/fixtures/acp"
)

func TestMain(m *testing.M) {
	if os.Getenv("TP_WRITER_FIXTURE") == "1" {
		dir, _ := os.Getwd()
		acp.Run(dir, acp.Fixture{Sessions: []acp.Session{{Cwd: dir, Branch: thread, Reply: "测试完成"}}})
		return
	}
	os.Exit(m.Run())
}

func TestWriterBusyRetainsOriginalThreadAndUnsentInput(t *testing.T) {
	t.Setenv("TP_WRITER_FIXTURE", "1")
	c, peer, cfg := setup(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	branch := filepath.Join(cfg.Root, "branch-0")
	if err := os.Mkdir(branch, 0700); err != nil {
		t.Fatal(err)
	}
	busy := filepath.Join(branch, "writer-busy")
	if err := os.WriteFile(busy, nil, 0600); err != nil {
		t.Fatal(err)
	}
	c.hooks.TestCLI = exe
	model, err := c.openModel(t.Context(), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.register(c.ctx, c.connection(), cfg, model); err != nil {
		t.Fatal(err)
	}
	r := c.current
	if _, err := c.Execute("local", encode(request{Text: "待发送的问题"})); err != nil {
		t.Fatal(err)
	}
	r.queue.Wait()
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(cfg.Root, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	trace := read("trace")
	if !c.snapshot().WriterBusy || strings.Count(trace, "session/resume") != 2 || strings.Contains(trace, "session/prompt") || strings.Contains(trace, "session/new") {
		t.Fatal(c.snapshot(), trace)
	}
	queue, paused := r.queue.Snapshot()
	if !paused || len(queue) != 1 || queue[0].Text != "待发送的问题" || len(r.pending) != 0 || r.config().Thread != thread {
		t.Fatal("writer conflict changed the input or session")
	}
	if err := os.Remove(busy); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Execute("resume", encode(request{})); err != nil {
		t.Fatal(err)
	}
	r.queue.Wait()
	trace = read("trace")
	if strings.Contains(trace, "session/new") || strings.Count(trace, "session/resume") != 3 || strings.Count(trace, "session/prompt") != 1 || peer.sends != 0 || c.snapshot().WriterBusy || c.snapshot().Paused || r.config().Thread != thread || peer.store.state.Config.Thread != thread || len(r.pending) != 0 {
		t.Fatal(c.snapshot(), trace)
	}
	if strings.Count(read("branch-0/turns.json"), "待发送的问题") != 1 {
		t.Fatal("missing or duplicated local input")
	}
}

func TestLocalToolUpdatesStayPrivate(t *testing.T) {
	c, _, _ := setup(t)
	c.studio.append(codex.Event{Kind: "tool", ID: "a", Text: "local-only"})
	c.studio.append(codex.Event{Kind: "tool", ID: "b", Text: "second"})
	c.studio.append(codex.Event{Kind: "tool", ID: "a", Text: "local-only", Method: "completed"})
	c.studio.append(codex.Event{Kind: "summary", Text: "local-only"})
	events, _ := c.studio.snapshot()
	if len(events) != 3 || events[0].Method != "completed" || strings.Contains(string(encode(c.groupView())), "local-only") {
		t.Fatal("invalid studio events")
	}
}
