//go:build linux && !sdl2

package display

import "unsafe"

func unsafeBytePtr(b *byte) unsafe.Pointer {
	return unsafe.Pointer(b)
}
