package profile

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Windows can report ACCESS_DENIED while a reader has the previous file
// open without FILE_SHARE_DELETE. Retry only the atomic rename of the
// already verified file. Never delete the last good checkpoint.
func replaceCheckpoint(tmp, path string) error {
	for delay := 10 * time.Millisecond; ; delay *= 2 {
		err := os.Rename(tmp, path)
		if err == nil || delay > 320*time.Millisecond {
			return err
		}
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) &&
			!errors.Is(err, windows.ERROR_SHARING_VIOLATION) &&
			!errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return err
		}
		time.Sleep(delay)
	}
}
