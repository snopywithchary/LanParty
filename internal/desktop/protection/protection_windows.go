// Package protection protects local desktop data for the current OS user.
package protection

import (
	"bytes"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

const maxSize = 16 << 20

// Seal uses the current-user DPAPI scope and empty entropy of memberships.dat.
func Seal(data []byte) ([]byte, error) {
	return dpapi(data, true)
}

func Open(data []byte) ([]byte, error) {
	return dpapi(data, false)
}

func dpapi(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 || len(data) > maxSize {
		return nil, errors.New("本机身份数据长度无效")
	}
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var output windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	} else {
		err = windows.CryptUnprotectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(output.Data)))
	if output.Data == nil || output.Size == 0 || output.Size > maxSize {
		return nil, errors.New("Windows 账户保护返回无效数据")
	}
	raw := unsafe.Slice(output.Data, output.Size)
	defer clear(raw)
	return bytes.Clone(raw), nil
}
