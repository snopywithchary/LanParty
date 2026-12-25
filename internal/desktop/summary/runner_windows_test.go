package summary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const answer = `{"batchNotes":[{"text":"已确认","sourceIds":["m-1"]}],"currentSummary":{"progress":[],"openQuestions":[],"actions":[]},"knowledgeCandidates":[],"fileRefs":[]}`

func synthetic() batch {
	return batch{Messages: []message{{ID: "m-1", Text: "已确认", From: "甲", TS: 1}}}
}

func events() string {
	return streamFor(answer)
}

func streamFor(reply string) string {
	text, _ := json.Marshal(reply)
	return "{\"type\":\"thread.started\"}\n{\"type\":\"turn.started\"}\n" + `{"type":"item.completed","item":{"type":"agent_message","text":` + string(text) + "}}\n{\"type\":\"turn.completed\"}\n"
}

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "codex.exe" {
		os.Exit(simulate(os.Args[1:]))
	}
	os.Exit(m.Run())
}

const help = "--ephemeral --skip-git-repo-check --ignore-user-config --ignore-rules --output-schema --sandbox read-only --json --strict-config --disable --enable"

func simulate(args []string) int {
	if len(args) < 2 {
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		return 2
	}
	flag := func(name string) bool {
		_, err := os.Stat(filepath.Join(filepath.Dir(exe), name))
		return err == nil
	}
	switch args[0] + " " + args[1] {
	case "exec --help":
		// A cold probe can finish after the 45 s publication check would
		// have expired, but still within the 60 s capability check.
		if flag("slow-summary-probe") {
			time.Sleep(47 * time.Second)
		}
		fmt.Println(help)
	case "features list":
		for _, name := range disabled {
			fmt.Println(name, "stable false")
		}
		fmt.Println("skip_host_skill_discovery stable true")
	case "login status":
		if flag("hold-summary-login") {
			time.Sleep(65 * time.Second)
		}
	case "exec --ignore-user-config":
		if os.Getenv("TONGPIN_PRIVATE_FIXTURE") != "" || os.Getenv("CODEX_THREAD_ID") != "" || os.Getenv("OPENAI_API_KEY") != "" {
			return 3
		}
		for _, arg := range []string{"--ignore-rules", "--skip-git-repo-check", "--ephemeral", "--json", "--sandbox", "read-only", "--strict-config", "--output-schema", "schema.json", `web_search="disabled"`, "mcp_servers={}", "project_doc_max_bytes=0", "tools.experimental_request_user_input.enabled=false", "tools.update_plan.enabled=false", "skills.include_instructions=false", "cloud.skills.enabled=false"} {
			if !slices.Contains(args, arg) {
				return 4
			}
		}
		if !strings.Contains(strings.Join(args, " "), strings.Join(switches(), " ")) {
			return 5
		}
		if data, err := os.ReadFile("schema.json"); err != nil || !bytes.Equal(data, outputSchema()) {
			return 6
		}
		payload, err := io.ReadAll(os.Stdin)
		if err == nil && len(payload) == 0 {
			fmt.Fprintln(os.Stderr, "No prompt provided via stdin.")
			return 1
		}
		if err != nil || !bytes.HasPrefix(payload, []byte(instruction)) {
			return 7
		}
		if flag("hold-summary") || strings.Contains(string(payload), "wait-test") {
			time.Sleep(30 * time.Second)
			return 10
		}
		want, _ := json.Marshal(synthetic())
		if !bytes.Equal(payload[len(instruction):], want) {
			var in batch
			if json.Unmarshal(payload[len(instruction):], &in) != nil || len(in.Messages) == 0 || !strings.HasPrefix(in.Messages[0].Text, "同频摘要测试") {
				return 8
			}
			note := item{Text: "测试摘要已完成", SourceIDs: []string{in.Messages[0].ID}}
			reply, _ := json.Marshal(result{Notes: []item{note}, Summary: sections{Progress: []item{note}, OpenQuestions: []item{}, Actions: []item{}}, Candidates: []item{}, Files: []string{}})
			fmt.Print(streamFor(string(reply)))
			return 0
		}
		fmt.Print(events())
	default:
		return 9
	}
	return 0
}

func TestSummaryProbeDeadline(t *testing.T) {
	r := runner{base: t.TempDir(), manual: filepath.Join(t.TempDir(), "codex.exe"), exe: "previous"}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	err := r.check(ctx)
	if err == nil || !strings.Contains(err.Error(), "检测超时") || r.exe != "" {
		t.Fatalf("expired check must report its deadline and leave no worker available, got %v", err)
	}
}

func TestNativeJobAndIsolation(t *testing.T) {
	t.Setenv("TONGPIN_PRIVATE_FIXTURE", "must not inherit")
	t.Setenv("CODEX_THREAD_ID", "synthetic-thread")
	t.Setenv("OPENAI_API_KEY", "synthetic-non-credential")
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "codex.exe")
	binary, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(exe, binary, 0700); err != nil {
		t.Fatal(err)
	}
	r := runner{manual: exe, base: t.TempDir()}
	if err = r.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	raw, err := r.execute(t.Context(), synthetic())
	if err != nil || string(raw) != answer {
		t.Fatal("isolated CLI result", err)
	}
	data := synthetic()
	data.Messages[0].Text = "wait-test"
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if _, err = r.execute(ctx, data); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("job was not cancelled", err)
	}
	if entries, err := os.ReadDir(r.base); err != nil || len(entries) != 0 {
		t.Fatal("temporary state retained", err)
	}
}

func TestRejectToolEventsAndMissingIsolation(t *testing.T) {
	stream := events()
	notice := `{"type":"item.completed","item":{"type":"error","message":"Code Mode is unavailable because code-mode host is disabled. Code mode will fail closed; enable features.code_mode_host."}}` + "\n"
	pre := strings.Replace(stream, `{"type":"turn.started"}`, notice+`{"type":"turn.started"}`, 1)
	if raw, err := final([]byte(pre)); err != nil || string(raw) != answer {
		t.Fatal("disabled code mode startup notice", err)
	}
	for _, bad := range []string{
		stream + stream,
		strings.Replace(stream, "agent_message", "command_execution", 1),
		strings.Replace(stream, "agent_message", "mcp_tool_call", 1),
		strings.Replace(stream, "agent_message", "web_search", 1),
		strings.Replace(stream, "turn.completed", "turn.failed", 1),
		strings.Replace(pre, "disabled", "enabled", 1),
		strings.Replace(pre, "error", "command_execution", 1),
		strings.Replace(stream, `{"type":"item.completed"`, notice+`{"type":"item.completed"`, 1),
		strings.Split(stream, "\n")[0],
	} {
		if _, err := final([]byte(bad)); err == nil {
			t.Fatal("accepted unsafe CLI result")
		}
	}
	if supported(help, "shell_tool stable false") || supported("--output-schema", "") {
		t.Fatal("accepted unsupported CLI")
	}
}

// Opt in to noninteractive installed CLI checks. No conversation is opened,
// no prompt is sent, and no command output or account information is logged.
func TestInstalledCapabilities(t *testing.T) {
	if os.Getenv("TONGPIN_SUMMARY_PROBE") != "1" {
		t.Skip("installed CLI probe not requested")
	}
	r := runner{base: t.TempDir(), manual: os.Getenv("TONGPIN_SUMMARY_CLI")}
	if err := r.check(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Explicit separate opt-in to one ephemeral model call, synthetic input only.
func TestInstalledSyntheticBatch(t *testing.T) {
	if os.Getenv("TONGPIN_SUMMARY_SYNTHETIC") != "1" {
		t.Skip("synthetic model call not requested")
	}
	r := runner{base: t.TempDir(), manual: os.Getenv("TONGPIN_SUMMARY_CLI")}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if err := r.check(ctx); err != nil {
		t.Fatal(err)
	}
	data := synthetic()
	data.Messages[0].Text = "模拟会议结论：测试灯亮绿色。请记录该结论。"
	data.Messages[0].TS = time.Now().UnixMilli()
	raw, err := r.execute(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if err = validate(raw, data); err != nil {
		t.Fatal(err)
	}
}
