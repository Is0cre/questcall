//go:build linux && !sdl2

package display

import (
	"fmt"
	"image"
	"os"
	"sync"
)

// LinuxBackend combines Wayland (or /dev/fb0 fallback) with evdev controller input.
type LinuxBackend struct {
	video     Backend
	evdev     *evdevReader
	events    chan Event
	closeOnce sync.Once
	stopCh    chan struct{}
}

// OpenBackend initializes the target Linux display at default 1280x720 and optional evdev input.
func OpenBackend(rotate string, swapAB, debugInput, withInput bool) (Backend, error) {
	return OpenBackendWithSize(0, 0, rotate, swapAB, debugInput, withInput)
}

// OpenBackendWithSize initializes the target Linux display at explicit size (or auto-detected / 1280x720).
func OpenBackendWithSize(width, height int, rotate string, swapAB, debugInput, withInput bool) (Backend, error) {
	var video Backend
	var wlErr, fbErr error

	if width <= 0 || height <= 0 {
		width, height = 1280, 720
		if fb, err := NewFBDevBackend(rotate); err == nil && fb != nil {
			if fw, fh := fb.ScreenSize(); fw > 0 && fh > 0 {
				width, height = fw, fh
			}
			if os.Getenv("WAYLAND_DISPLAY") == "" {
				video = fb
			} else {
				_ = fb.Close()
			}
		}
	}

	if video == nil && os.Getenv("WAYLAND_DISPLAY") != "" {
		if wl, err := NewWaylandBackend(width, height, "QuestCall"); err == nil && wl != nil {
			video = wl
		} else {
			wlErr = err
			if err != nil {
				fmt.Fprintf(os.Stderr, "[display] wayland unavailable (%v); trying /dev/fb0 fallback\n", err)
			}
		}
	}
	if video == nil {
		if fb, err := NewFBDevBackend(rotate); err == nil && fb != nil {
			video = fb
		} else {
			fbErr = err
		}
	}
	if video == nil {
		return nil, fmt.Errorf("no display backend available (wayland=%v fbdev=%v)", wlErr, fbErr)
	}

	lb := &LinuxBackend{
		video:  video,
		events: make(chan Event, 64),
		stopCh: make(chan struct{}),
	}

	if withInput {
		lb.evdev = startEvdev(lb.events, swapAB, debugInput)
	}

	if videoEvents := video.Events(); videoEvents != nil {
		go func() {
			for {
				select {
				case <-lb.stopCh:
					return
				case ev, ok := <-videoEvents:
					if !ok {
						return
					}
					select {
					case lb.events <- ev:
					default:
					}
				}
			}
		}()
	}

	return lb, nil
}

func (lb *LinuxBackend) ScreenSize() (int, int) {
	if lb == nil || lb.video == nil {
		return 0, 0
	}
	return BackendScreenSize(lb.video, 1280, 720)
}

func (lb *LinuxBackend) Present(frame *image.RGBA) error {
	return lb.video.Present(frame)
}

func (lb *LinuxBackend) Events() <-chan Event {
	return lb.events
}

func (lb *LinuxBackend) Close() error {
	lb.closeOnce.Do(func() {
		close(lb.stopCh)
		if lb.evdev != nil {
			lb.evdev.Close()
		}
		_ = lb.video.Close()
	})
	return nil
}
