//go:build unix

package task

import (
	"os"
	"syscall"
)

func singleLink(f *os.File) bool {
	var info syscall.Stat_t
	return syscall.Fstat(int(f.Fd()), &info) == nil && info.Nlink == 1
}
