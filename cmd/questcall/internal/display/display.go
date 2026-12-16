package display

import (
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"os"
)

// EventKind identifies normalized gamepad and keyboard actions.
type EventKind int

const (
	EventNone EventKind = iota
	EventLeft
	EventRight
	EventUp
	EventDown
	EventTalkDown
	EventTalkUp
	EventPlay
	EventClipPrev
	EventClipNext
	EventPlayTogether
	EventSetup
	EventMockIncoming
	EventBackground
	EventQuit
)

// Event is an input event emitted by a display/input backend.
type Event struct {
	Kind EventKind
}

// Backend abstracts presenting RGBA frames and reading input events.
type Backend interface {
	Present(frame *image.RGBA) error
	Events() <-chan Event
	Close() error
}

// Sizer is optionally implemented by backends that report native display resolution.
type Sizer interface {
	ScreenSize() (int, int)
}

// MainLoopRunner is implemented by desktop backends (like SDL2) that must own the OS main thread.
type MainLoopRunner interface {
	RunMainLoop(appLoop func())
}

// BackendScreenSize returns b's logical width and height, falling back to defW x defH.
func BackendScreenSize(b Backend, defW, defH int) (int, int) {
	if s, ok := b.(Sizer); ok {
		if w, h := s.ScreenSize(); w > 0 && h > 0 {
			return w, h
		}
	}
	return defW, defH
}

// LoadSplashRGBA loads an image file and scales/centers it onto a w x h RGBA canvas.
func LoadSplashRGBA(path string, w, h int) (*image.RGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open splash %q: %w", path, err)
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode splash %q: %w", path, err)
	}

	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sb := src.Bounds()
	if sb.Dx() == w && sb.Dy() == h {
		draw.Draw(dst, dst.Bounds(), src, sb.Min, draw.Src)
		return dst, nil
	}

	for y := 0; y < h; y++ {
		sy := sb.Min.Y + (y*sb.Dy())/h
		for x := 0; x < w; x++ {
			sx := sb.Min.X + (x*sb.Dx())/w
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst, nil
}
