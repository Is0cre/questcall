//go:build linux && !sdl2

package display

import (
	"fmt"
	"image"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const (
	fbioGetVScreenInfo = 0x4600
	fbioGetFScreenInfo = 0x4602
)

type fbBitfield struct {
	offset   uint32
	length   uint32
	msbRight uint32
}

type fbVarScreenInfo struct {
	xres         uint32
	yres         uint32
	xresVirtual  uint32
	yresVirtual  uint32
	xoffset      uint32
	yoffset      uint32
	bitsPerPixel uint32
	grayscale    uint32
	red          fbBitfield
	green        fbBitfield
	blue         fbBitfield
	transp       fbBitfield
	nonstd       uint32
	activate     uint32
	height       uint32
	width        uint32
	accelFlags   uint32
	pixclock     uint32
	leftMargin   uint32
	rightMargin  uint32
	upperMargin  uint32
	lowerMargin  uint32
	hsyncLen     uint32
	vsyncLen     uint32
	sync         uint32
	vmode        uint32
	rotate       uint32
	colorspace   uint32
	reserved     [4]uint32
}

type fbFixScreenInfo struct {
	id         [16]byte
	smemStart  uint64
	smemLen    uint32
	fbType     uint32
	typeAux    uint32
	visual     uint32
	xpanstep   uint16
	ypanstep   uint16
	ywrapstep  uint16
	_          uint16
	lineLength uint32
	mmioStart  uint64
	mmioLen    uint32
	accel      uint32
	caps       uint16
	reserved   [2]uint16
}

// FBDevBackend renders directly onto /dev/fb0 (used when Sway/Wayland is not running).
type FBDevBackend struct {
	f          *os.File
	mem        []byte
	xres       int
	yres       int
	bpp        int
	lineLength int
	rotateDeg  int
	events     chan Event
}

// NewFBDevBackend opens /dev/fb0 and mmaps its framebuffer.
func NewFBDevBackend(rotate string) (*FBDevBackend, error) {
	f, err := os.OpenFile("/dev/fb0", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/fb0: %w", err)
	}

	var vinfo fbVarScreenInfo
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fbioGetVScreenInfo, uintptr(unsafe.Pointer(&vinfo))); errno != 0 {
		f.Close()
		return nil, fmt.Errorf("FBIOGET_VSCREENINFO: %w", errno)
	}
	var finfo fbFixScreenInfo
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fbioGetFScreenInfo, uintptr(unsafe.Pointer(&finfo))); errno != 0 {
		f.Close()
		return nil, fmt.Errorf("FBIOGET_FSCREENINFO: %w", errno)
	}

	mapSize := int(finfo.lineLength) * int(vinfo.yresVirtual)
	if mapSize <= 0 {
		mapSize = int(finfo.smemLen)
	}
	mem, err := syscall.Mmap(int(f.Fd()), 0, mapSize, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("mmap /dev/fb0: %w", err)
	}

	rot := resolveRotation(rotate, int(vinfo.xres), int(vinfo.yres))
	return &FBDevBackend{
		f:          f,
		mem:        mem,
		xres:       int(vinfo.xres),
		yres:       int(vinfo.yres),
		bpp:        int(vinfo.bitsPerPixel),
		lineLength: int(finfo.lineLength),
		rotateDeg:  rot,
		events:     make(chan Event, 32),
	}, nil
}

func resolveRotation(rotate string, xres, yres int) int {
	switch strings.ToLower(strings.TrimSpace(rotate)) {
	case "0":
		return 0
	case "90":
		return 90
	case "180":
		return 180
	case "270":
		return 270
	default:
		if data, err := os.ReadFile("/sys/class/graphics/fbcon/rotate"); err == nil {
			switch strings.TrimSpace(string(data)) {
			case "1":
				return 90
			case "2":
				return 180
			case "3":
				return 270
			}
		}
		if xres < yres {
			return 270
		}
		return 0
	}
}

func (fb *FBDevBackend) Present(frame *image.RGBA) error {
	if fb == nil || frame == nil {
		return nil
	}
	sb := frame.Bounds()
	sw, sh := sb.Dx(), sb.Dy()

	for y := 0; y < fb.yres; y++ {
		rowOff := y * fb.lineLength
		for x := 0; x < fb.xres; x++ {
			var sx, sy int
			switch fb.rotateDeg {
			case 90:
				sx = (y * sw) / fb.yres
				sy = ((fb.xres - 1 - x) * sh) / fb.xres
			case 180:
				sx = ((fb.xres - 1 - x) * sw) / fb.xres
				sy = ((fb.yres - 1 - y) * sh) / fb.yres
			case 270:
				sx = ((fb.yres - 1 - y) * sw) / fb.yres
				sy = (x * sh) / fb.xres
			default:
				sx = (x * sw) / fb.xres
				sy = (y * sh) / fb.yres
			}
			sOff := sy*frame.Stride + sx*4
			r, g, b := frame.Pix[sOff+0], frame.Pix[sOff+1], frame.Pix[sOff+2]
			switch fb.bpp {
			case 32:
				off := rowOff + x*4
				if off+3 < len(fb.mem) {
					fb.mem[off+0] = b
					fb.mem[off+1] = g
					fb.mem[off+2] = r
					fb.mem[off+3] = 0xFF
				}
			case 16:
				off := rowOff + x*2
				if off+1 < len(fb.mem) {
					v := uint16(r>>3)<<11 | uint16(g>>2)<<5 | uint16(b>>3)
					fb.mem[off+0] = byte(v)
					fb.mem[off+1] = byte(v >> 8)
				}
			}
		}
	}
	return nil
}

func (fb *FBDevBackend) ScreenSize() (int, int) {
	if fb == nil {
		return 0, 0
	}
	if fb.rotateDeg == 90 || fb.rotateDeg == 270 {
		return fb.yres, fb.xres
	}
	return fb.xres, fb.yres
}

func (fb *FBDevBackend) Events() <-chan Event {
	if fb == nil {
		return nil
	}
	return fb.events
}

func (fb *FBDevBackend) Close() error {
	if fb == nil {
		return nil
	}
	if fb.mem != nil {
		_ = syscall.Munmap(fb.mem)
		fb.mem = nil
	}
	if fb.f != nil {
		_ = fb.f.Close()
		fb.f = nil
	}
	return nil
}
