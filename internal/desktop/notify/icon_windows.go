package notify

import (
	"encoding/binary"
	"errors"
	"unsafe"
)

// The embedded application ICO contains a 32-bit 32x32 DIB. Build both
// variants once, retaining the original artwork and transparency elsewhere.
func iconImage(ico []byte, badge bool) ([]byte, error) {
	invalid := errors.New("同频托盘图标无效")
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	if len(ico) < 6 || u32(ico) != 0x10000 {
		return nil, invalid
	}
	count := int(u16(ico[4:]))
	if count > (len(ico)-6)/16 {
		return nil, invalid
	}
	for i := range count {
		item := ico[6+16*i:]
		if item[0] != 32 || item[1] != 32 || u16(item[6:]) != 32 {
			continue
		}
		size, offset := int64(u32(item[8:])), int64(u32(item[12:]))
		const pixels = 32 * 32 * 4
		if size != 40+pixels+32*4 || offset+size > int64(len(ico)) {
			return nil, invalid
		}
		src := ico[offset : offset+size]
		if u32(src) != 40 || u32(src[4:]) != 32 || u32(src[8:]) != 64 || u16(src[14:]) != 32 || u32(src[16:]) != 0 {
			return nil, invalid
		}
		if !badge {
			return src, nil
		}
		out := append([]byte(nil), src...)
		for y := 0; y < 14; y++ {
			for x := 18; x < 32; x++ {
				r := (x-25)*(x-25) + (y-6)*(y-6)
				if r > 44 {
					continue
				}
				pos := 40 + ((31-y)*32+x)*4
				color := uint32(0xfffa353d)
				if r > 29 {
					color = 0xffffffff
				}
				binary.LittleEndian.PutUint32(out[pos:], color)
				out[40+pixels+(31-y)*4+x/8] &^= 0x80 >> (x % 8)
			}
		}
		return out, nil
	}
	return nil, invalid
}

func loadIcon(ico []byte, badge bool) (uintptr, error) {
	if len(ico) == 0 {
		id := uintptr(32512) // shared application icon
		if badge {
			id = 32516
		}
		icon, _, err := user.NewProc("LoadIconW").Call(0, id)
		if icon == 0 {
			return 0, err
		}
		return icon, nil
	}
	data, err := iconImage(ico, badge)
	if err != nil {
		return 0, err
	}
	h, _, err := user.NewProc("CreateIconFromResourceEx").Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 1, 0x30000, 32, 32, 0)
	if h == 0 {
		return 0, err
	}
	return h, nil
}
