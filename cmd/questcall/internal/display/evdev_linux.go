//go:build linux && !sdl2

package display

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"unsafe"
)

const (
	evKey = 0x01
	evAbs = 0x03

	absX     = 0x00
	absY     = 0x01
	absHat0X = 0x10
	absHat0Y = 0x11

	keyEsc       = 1
	keyBackspace = 14
	keyTab       = 15
	keyQ         = 16
	keyW         = 17
	keyY         = 21
	keyEnter     = 28
	keyA         = 30
	keyS         = 31
	keyH         = 35
	keyB         = 48
	keyM         = 50
	keySpace     = 57
	keyUp         = 103
	keyLeft       = 105
	keyRight      = 106
	keyDown       = 108
	keyLeftBrace  = 26
	keyRightBrace = 27
	keyPageUp     = 104
	keyPageDown   = 109
	btnSouth      = 304 // B on X55 retrogame_joypad
	btnEast       = 305 // A on X55 retrogame_joypad
	btnNorth      = 307 // Y on retrogame_joypad
	btnTL         = 310 // LB shoulder button
	btnTR         = 311 // RB shoulder button
	btnSelect     = 314
	btnStart      = 315
	btnDpadUp     = 544
	btnDpadDown   = 545
	btnDpadLeft   = 546
	btnDpadRight  = 547

	eviocGAbs0 = 0x80184540
	eviocGAbs1 = 0x80184541
)

type absInfo struct {
	value      int32
	minimum    int32
	maximum    int32
	fuzz       int32
	flat       int32
	resolution int32
}

type evdevReader struct {
	swapAB     bool
	debugInput bool
	out        chan<- Event
	mu          sync.Mutex
	selectHeld  bool
	startHeld   bool
	selectCombo bool
	files       []*os.File
	stopOnce   sync.Once
	stopCh     chan struct{}
}

func startEvdev(out chan<- Event, swapAB, debugInput bool) *evdevReader {
	r := &evdevReader{
		swapAB:     swapAB,
		debugInput: debugInput,
		out:        out,
		stopCh:     make(chan struct{}),
	}

	paths, _ := filepath.Glob("/dev/input/event*")
	sort.Strings(paths)
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		r.files = append(r.files, f)
		go r.readDevice(p, f)
	}
	if len(r.files) == 0 {
		fmt.Fprintln(os.Stderr, "[input] /dev/input/event* not accessible; gamepad input disabled (Wayland keyboard remains active)")
	}
	return r
}

func (r *evdevReader) readDevice(path string, f *os.File) {
	var absXInfo, absYInfo absInfo
	hasAbsX := false
	hasAbsY := false
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), eviocGAbs0, uintptr(unsafe.Pointer(&absXInfo))); errno == 0 {
		if absXInfo.maximum > absXInfo.minimum {
			hasAbsX = true
		}
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), eviocGAbs1, uintptr(unsafe.Pointer(&absYInfo))); errno == 0 {
		if absYInfo.maximum > absYInfo.minimum {
			hasAbsY = true
		}
	}

	var buf [24]byte
	lastHat := int32(0)
	lastHatY := int32(0)
	lastStickDir := 0
	lastStickYDir := 0

	for {
		select {
		case <-r.stopCh:
			return
		default:
		}
		n, err := f.Read(buf[:])
		if err != nil || n < 24 {
			return
		}
		evType := binary.LittleEndian.Uint16(buf[16:18])
		evCode := binary.LittleEndian.Uint16(buf[18:20])
		evVal := int32(binary.LittleEndian.Uint32(buf[20:24]))

		if r.debugInput && evType != 0 {
			fmt.Fprintf(os.Stderr, "[evdev %s] type=%d code=%d val=%d\n", filepath.Base(path), evType, evCode, evVal)
		}

		switch evType {
		case evKey:
			r.handleKey(evCode, evVal)
		case evAbs:
			switch evCode {
			case absHat0X:
				if evVal < 0 && lastHat >= 0 {
					r.emit(EventLeft)
				} else if evVal > 0 && lastHat <= 0 {
					r.emit(EventRight)
				}
				lastHat = evVal
			case absHat0Y:
				if evVal < 0 && lastHatY >= 0 {
					r.emit(EventUp)
				} else if evVal > 0 && lastHatY <= 0 {
					r.emit(EventDown)
				}
				lastHatY = evVal
			case absX:
				if !hasAbsX {
					continue
				}
				mid := (absXInfo.maximum + absXInfo.minimum) / 2
				span := (absXInfo.maximum - absXInfo.minimum) / 2
				if span <= 0 {
					continue
				}
				dir := 0
				if evVal < mid-(span*6)/10 {
					dir = -1
				} else if evVal > mid+(span*6)/10 {
					dir = 1
				}
				if dir == -1 && lastStickDir != -1 {
					r.emit(EventLeft)
				} else if dir == 1 && lastStickDir != 1 {
					r.emit(EventRight)
				}
				lastStickDir = dir
			case absY:
				if !hasAbsY {
					continue
				}
				mid := (absYInfo.maximum + absYInfo.minimum) / 2
				span := (absYInfo.maximum - absYInfo.minimum) / 2
				if span <= 0 {
					continue
				}
				dir := 0
				if evVal < mid-(span*6)/10 {
					dir = -1
				} else if evVal > mid+(span*6)/10 {
					dir = 1
				}
				if dir == -1 && lastStickYDir != -1 {
					r.emit(EventUp)
				} else if dir == 1 && lastStickYDir != 1 {
					r.emit(EventDown)
				}
				lastStickYDir = dir
			}
		}
	}
}

func (r *evdevReader) handleKey(code uint16, val int32) {
	talkBtn := uint16(btnSouth)
	playBtn := uint16(btnEast)
	if r.swapAB {
		talkBtn, playBtn = btnEast, btnSouth
	}

	switch code {
	case btnDpadLeft, keyLeft:
		if val == 1 || val == 2 {
			r.emit(EventLeft)
		}
	case btnDpadRight, keyRight:
		if val == 1 || val == 2 {
			r.emit(EventRight)
		}
	case btnDpadUp, keyUp, keyW:
		if val == 1 || val == 2 {
			r.emit(EventUp)
		}
	case btnDpadDown, keyDown, keyS:
		if val == 1 || val == 2 {
			r.emit(EventDown)
		}
	case talkBtn, keyA, keySpace:
		if val == 1 {
			r.emit(EventTalkDown)
		} else if val == 0 {
			r.emit(EventTalkUp)
		}
	case playBtn, keyB, keyEnter:
		if val == 1 {
			r.emit(EventPlay)
		}
	case btnTL, keyLeftBrace, keyPageUp:
		if val == 1 {
			r.emit(EventClipPrev)
		}
	case btnTR, keyRightBrace, keyPageDown:
		if val == 1 {
			r.emit(EventClipNext)
		}
	case btnNorth, keyY:
		if val == 1 {
			r.emit(EventPlayTogether)
		}
	case keyTab:
		if val == 1 {
			r.emit(EventSetup)
		}
	case keyM:
		if val == 1 {
			r.emit(EventMockIncoming)
		}
	case keyBackspace, keyH:
		if val == 1 {
			r.emit(EventBackground)
		}
	case keyEsc, keyQ:
		if val == 1 {
			r.emit(EventQuit)
		}
	case btnSelect:
		r.mu.Lock()
		var triggerQuit, triggerSetup bool
		if val != 0 {
			r.selectHeld = true
			if r.startHeld {
				r.selectCombo = true
				triggerQuit = true
			}
		} else {
			if r.selectHeld && !r.selectCombo {
				triggerSetup = true
			}
			r.selectHeld = false
			if !r.startHeld {
				r.selectCombo = false
			}
		}
		r.mu.Unlock()
		if triggerQuit {
			r.emit(EventQuit)
		} else if triggerSetup {
			r.emit(EventSetup)
		}
	case btnStart:
		r.mu.Lock()
		var triggerQuit, triggerBackground bool
		if val != 0 {
			r.startHeld = true
			if r.selectHeld {
				r.selectCombo = true
				triggerQuit = true
			}
		} else {
			if r.startHeld && !r.selectCombo {
				triggerBackground = true
			}
			r.startHeld = false
			if !r.selectHeld {
				r.selectCombo = false
			}
		}
		r.mu.Unlock()
		if triggerQuit {
			r.emit(EventQuit)
		} else if triggerBackground {
			r.emit(EventBackground)
		}
	}
}

func (r *evdevReader) emit(kind EventKind) {
	select {
	case <-r.stopCh:
	case r.out <- Event{Kind: kind}:
	default:
	}
}

func (r *evdevReader) Close() {
	r.stopOnce.Do(func() {
		close(r.stopCh)
		for _, f := range r.files {
			_ = f.Close()
		}
	})
}
