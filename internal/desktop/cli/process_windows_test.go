package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The copy named codex.exe implements only the probe and one long-running
// parent/child pair. It never opens a real Codex profile.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) != "codex.exe" || os.Getenv("TP_CLI_HELPER") != "1" {
		os.Exit(m.Run())
	}
	switch {
	case len(os.Args) == 2 && os.Args[1] == "--version":
		fmt.Println("codex-cli 0.180.0-alpha.5")
	case len(os.Args) == 3 && os.Args[1] == "app-server" && os.Args[2] == "--help":
		fmt.Println("options: --stdio")
	case len(os.Args) == 3 && os.Args[1] == "app-server" && os.Args[2] == "--stdio":
		child := exec.Command(os.Args[0], "sleep")
		if child.Start() != nil {
			os.Exit(3)
		}
		fmt.Println(child.Process.Pid)
		child.Wait()
	case len(os.Args) == 2 && os.Args[1] == "sleep":
		time.Sleep(time.Minute)
	default:
		os.Exit(2)
	}
}

func fakeCLI(t *testing.T) string {
	t.Helper()
	t.Setenv("TP_CLI_HELPER", "1")
	path := filepath.Join(physicalTempDir(t), "codex.exe")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	return path
}

func TestNativeProbeAndProcessCleanup(t *testing.T) {
	path := fakeCLI(t)
	result, err := resolve(context.Background(), `"`+path+`"`, "", probe)
	if err != nil || result.Source != Manual || result.Version != "0.180.0-alpha.5" {
		t.Fatalf("%+v %v", result, err)
	}
	cmd := exec.Command(result.Path, "app-server", "--stdio")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	process, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer process.Wait()
	defer process.Kill()
	timeout := time.AfterFunc(15*time.Second, func() { process.Kill() })
	defer timeout.Stop()
	var child uint32
	if _, err = fmt.Fscan(pipe, &child); err != nil {
		t.Fatal(err)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, child)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("console not hidden")
	}
	if process.Kill() != nil || process.Kill() != nil || process.Wait() == nil {
		t.Fatal("expected forced termination")
	}
	if status, err := windows.WaitForSingleObject(h, 5000); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("child survived: %v %v", status, err)
	}
}

func TestInstalledDesktop(t *testing.T) {
	if os.Getenv("TONGPIN_CLI_SMOKE") != "1" {
		t.Skip("opt-in local installation check")
	}
	t.Log("running", len(running()), "registered", len(registered()))
	info, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	t.Log(info.Source, info.Version, info.Path)
}
