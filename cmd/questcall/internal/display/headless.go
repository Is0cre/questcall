package display

import (
	"image"
	"sync"
)

// HeadlessBackend captures presented frames in memory for tests and CLI previews.
type HeadlessBackend struct {
	mu        sync.Mutex
	Width     int
	Height    int
	lastFrame *image.RGBA
	events    chan Event
	closed    bool
}

// ScreenSize returns the configured logical resolution (default 1280x720).
func (h *HeadlessBackend) ScreenSize() (int, int) {
	if h == nil || h.Width <= 0 || h.Height <= 0 {
		return 1280, 720
	}
	return h.Width, h.Height
}

// NewHeadlessBackend creates an in-memory Backend.
func NewHeadlessBackend() *HeadlessBackend {
	return &HeadlessBackend{
		events: make(chan Event, 32),
	}
}

func (h *HeadlessBackend) Present(frame *image.RGBA) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if frame != nil {
		cp := image.NewRGBA(frame.Bounds())
		copy(cp.Pix, frame.Pix)
		h.lastFrame = cp
	}
	return nil
}

func (h *HeadlessBackend) Events() <-chan Event {
	return h.events
}

// PushEvent injects a synthetic input event (used in unit tests and --self-test).
func (h *HeadlessBackend) PushEvent(ev Event) {
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if !closed {
		h.events <- ev
	}
}

// LastFrame returns a copy of the most recently presented frame.
func (h *HeadlessBackend) LastFrame() *image.RGBA {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastFrame
}

func (h *HeadlessBackend) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.events)
	}
	return nil
}
