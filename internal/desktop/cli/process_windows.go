package cli

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Process owns the job until Wait or Kill. Call Wait even after Kill.
type Process struct {
	stop func() error
	wait func() error
}

func (p *Process) Kill() error { return p.stop() }
func (p *Process) Wait() error { return p.wait() }

// Start preserves pipes set by the caller. Suspend before assigning the job
// so even a child launched immediately by the CLI cannot escape cleanup.
func Start(cmd *exec.Cmd) (*Process, error) {
	if !filepath.IsAbs(cmd.Path) || !strings.EqualFold(filepath.Ext(cmd.Path), ".exe") {
		return nil, errors.New("CLI 必须是绝对路径的可执行文件")
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	stop := sync.OnceValue(func() error {
		// Closing the final job handle alone can report exit code 0 even
		// on a forced stop. Terminate explicitly before releasing it.
		err := windows.TerminateJobObject(job, 1)
		return errors.Join(err, windows.CloseHandle(job))
	})
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 2 * time.Second
	}
	if err = cmd.Start(); err != nil {
		stop()
		return nil, err
	}
	if err = attachAndResume(job, uint32(cmd.Process.Pid)); err != nil {
		stop()
		cmd.Process.Kill()
		cmd.Wait()
		return nil, err
	}
	return &Process{stop: stop, wait: sync.OnceValue(func() error {
		err := cmd.Wait()
		if closeErr := stop(); err == nil {
			return closeErr
		}
		return err
	})}, nil
}

// os/exec closes CreateProcess's thread handle. Only the suspended primary
// thread exists at this point. A failed lookup aborts startup.
func attachAndResume(job windows.Handle, pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err = windows.AssignProcessToJobObject(job, h); err != nil {
		return err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var thread windows.ThreadEntry32
	thread.Size = uint32(unsafe.Sizeof(thread))
	for err = windows.Thread32First(snapshot, &thread); err == nil; err = windows.Thread32Next(snapshot, &thread) {
		if thread.OwnerProcessID != pid {
			continue
		}
		t, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, thread.ThreadID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(t)
		_, err = windows.ResumeThread(t)
		return err
	}
	return err
}
