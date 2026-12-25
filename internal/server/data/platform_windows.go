package data

import (
	"errors"
	"io"
	"unsafe"

	"golang.org/x/sys/windows"
)

type directoryLock windows.Handle

func (l directoryLock) Close() error { return windows.CloseHandle(windows.Handle(l)) }

// Zero sharing denies even a second handle in the same process. Windows
// releases the handle automatically on process death. File existence is not a lock.
func acquire(path string) (io.Closer, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, ErrInUse
	}
	if err != nil {
		return nil, err
	}
	return directoryLock(h), nil
}

func protect(key []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(key)), Data: &key[0]}
	var out windows.DataBlob
	// User scope only. The service must restart under the same Windows account.
	err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	if err != nil {
		return nil, err
	}
	return copyBlob(out)
}

func unprotect(blob []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var out windows.DataBlob
	err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	if err != nil {
		return nil, err
	}
	return copyBlob(out)
}

func copyBlob(blob windows.DataBlob) ([]byte, error) {
	if blob.Data == nil {
		return nil, errors.New("DPAPI 未返回数据")
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(blob.Data)))
	buf := unsafe.Slice(blob.Data, blob.Size)
	defer clear(buf)
	if len(buf) == 0 || len(buf) > maxEnvelope {
		return nil, errors.New("DPAPI 数据大小无效")
	}
	return append([]byte(nil), buf...), nil
}
