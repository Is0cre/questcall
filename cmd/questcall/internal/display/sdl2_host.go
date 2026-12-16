//go:build sdl2

package display

/*
#cgo pkg-config: sdl2
#include <SDL2/SDL.h>

static int x55_sdl_init(int w, int h, const char *title, SDL_Window **win, SDL_Renderer **ren, SDL_Texture **tex) {
    if (SDL_Init(SDL_INIT_VIDEO | SDL_INIT_GAMECONTROLLER | SDL_INIT_EVENTS) != 0) {
        return -1;
    }
    *win = SDL_CreateWindow(title, SDL_WINDOWPOS_CENTERED, SDL_WINDOWPOS_CENTERED, w, h, SDL_WINDOW_SHOWN);
    if (!*win) {
        return -2;
    }
    *ren = SDL_CreateRenderer(*win, -1, SDL_RENDERER_ACCELERATED | SDL_RENDERER_PRESENTVSYNC);
    if (!*ren) {
        *ren = SDL_CreateRenderer(*win, -1, SDL_RENDERER_SOFTWARE);
    }
    if (!*ren) {
        return -3;
    }
    *tex = SDL_CreateTexture(*ren, SDL_PIXELFORMAT_ABGR8888, SDL_TEXTUREACCESS_STREAMING, w, h);
    if (!*tex) {
        return -4;
    }
    for (int i = 0; i < SDL_NumJoysticks(); i++) {
        if (SDL_IsGameController(i)) {
            SDL_GameControllerOpen(i);
        }
    }
    return 0;
}

static void x55_sdl_present(SDL_Renderer *ren, SDL_Texture *tex, const void *pixels, int pitch) {
    SDL_UpdateTexture(tex, NULL, pixels, pitch);
    SDL_RenderClear(ren);
    SDL_RenderCopy(ren, tex, NULL, NULL);
    SDL_RenderPresent(ren);
}

static void x55_sdl_destroy(SDL_Window *win, SDL_Renderer *ren, SDL_Texture *tex) {
    if (tex) SDL_DestroyTexture(tex);
    if (ren) SDL_DestroyRenderer(ren);
    if (win) SDL_DestroyWindow(win);
    SDL_Quit();
}
*/
import "C"
import (
	"fmt"
	"image"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

// SDL2Backend renders 1280x720 frames in a desktop SDL2 window for local host testing.
type SDL2Backend struct {
	w          int
	h          int
	swapAB     bool
	debugInput bool
	win        *C.SDL_Window
	ren        *C.SDL_Renderer
	tex        *C.SDL_Texture
	events     chan Event

	mu        sync.Mutex
	pending   *image.RGBA
	dirty     bool
	quit      bool
	quitOnce  sync.Once
	quitCh    chan struct{}
	backHeld  bool
	startHeld bool
	comboHeld bool
}

// OpenBackend initializes SDL2 on the host desktop at 1280x720.
func OpenBackend(rotate string, swapAB, debugInput, withInput bool) (Backend, error) {
	return OpenBackendWithSize(1280, 720, rotate, swapAB, debugInput, withInput)
}

// OpenBackendWithSize initializes SDL2 on the host desktop at w x h.
func OpenBackendWithSize(w, h int, rotate string, swapAB, debugInput, withInput bool) (Backend, error) {
	if w <= 0 || h <= 0 {
		w, h = 1280, 720
	}
	return &SDL2Backend{
		w:          w,
		h:          h,
		swapAB:     swapAB,
		debugInput: debugInput,
		events:     make(chan Event, 64),
		quitCh:     make(chan struct{}),
	}, nil
}

func (s *SDL2Backend) ScreenSize() (int, int) {
	if s == nil {
		return 1280, 720
	}
	return s.w, s.h
}

// RunMainLoop initializes SDL2 on the calling OS thread and pumps UI events + rendering.
func (s *SDL2Backend) RunMainLoop(appLoop func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	title := C.CString(fmt.Sprintf("QuestCall Host Preview (%dx%d)", s.w, s.h))
	defer C.free(unsafe.Pointer(title))

	if rc := C.x55_sdl_init(C.int(s.w), C.int(s.h), title, &s.win, &s.ren, &s.tex); rc != 0 {
		fmt.Printf("SDL_Init failed (%d): %s\n", rc, C.GoString(C.SDL_GetError()))
		return
	}
	defer C.x55_sdl_destroy(s.win, s.ren, s.tex)

	go func() {
		appLoop()
		_ = s.Close()
	}()

	var ev C.SDL_Event
	for {
		for C.SDL_PollEvent(&ev) != 0 {
			s.handleSDLEvent(&ev)
		}

		s.mu.Lock()
		quit := s.quit
		var frame *image.RGBA
		if s.dirty && s.pending != nil {
			frame = s.pending
			s.dirty = false
		}
		s.mu.Unlock()

		if quit {
			return
		}
		if frame != nil {
			C.x55_sdl_present(s.ren, s.tex, unsafe.Pointer(&frame.Pix[0]), C.int(frame.Stride))
		}
		time.Sleep(16 * time.Millisecond)
	}
}

func (s *SDL2Backend) handleSDLEvent(ev *C.SDL_Event) {
	evType := *(*C.Uint32)(unsafe.Pointer(ev))
	switch evType {
	case C.SDL_QUIT:
		s.emit(EventQuit)
	case C.SDL_KEYDOWN, C.SDL_KEYUP:
		kev := (*C.SDL_KeyboardEvent)(unsafe.Pointer(ev))
		if kev.repeat != 0 {
			return
		}
		pressed := kev._type == C.SDL_KEYDOWN
		switch kev.keysym.sym {
		case C.SDLK_LEFT:
			if pressed {
				s.emit(EventLeft)
			}
		case C.SDLK_RIGHT:
			if pressed {
				s.emit(EventRight)
			}
		case C.SDLK_UP, C.SDLK_w:
			if pressed {
				s.emit(EventUp)
			}
		case C.SDLK_DOWN, C.SDLK_s:
			if pressed {
				s.emit(EventDown)
			}
		case C.SDLK_a, C.SDLK_SPACE:
			if pressed {
				s.emit(EventTalkDown)
			} else {
				s.emit(EventTalkUp)
			}
		case C.SDLK_b, C.SDLK_RETURN:
			if pressed {
				s.emit(EventPlay)
			}
		case C.SDLK_LEFTBRACKET, C.SDLK_PAGEUP:
			if pressed {
				s.emit(EventClipPrev)
			}
		case C.SDLK_RIGHTBRACKET, C.SDLK_PAGEDOWN:
			if pressed {
				s.emit(EventClipNext)
			}
		case C.SDLK_y:
			if pressed {
				s.emit(EventPlayTogether)
			}
		case C.SDLK_TAB:
			if pressed {
				s.emit(EventSetup)
			}
		case C.SDLK_m:
			if pressed {
				s.emit(EventMockIncoming)
			}
		case C.SDLK_BACKSPACE, C.SDLK_h:
			if pressed {
				s.emit(EventBackground)
			}
		case C.SDLK_ESCAPE, C.SDLK_q:
			if pressed {
				s.emit(EventQuit)
			}
		}
	case C.SDL_CONTROLLERDEVICEADDED:
		cdev := (*C.SDL_ControllerDeviceEvent)(unsafe.Pointer(ev))
		if C.SDL_IsGameController(cdev.which) == C.SDL_TRUE {
			C.SDL_GameControllerOpen(cdev.which)
		}
	case C.SDL_CONTROLLERBUTTONDOWN, C.SDL_CONTROLLERBUTTONUP:
		bev := (*C.SDL_ControllerButtonEvent)(unsafe.Pointer(ev))
		pressed := bev._type == C.SDL_CONTROLLERBUTTONDOWN
		talkBtn := C.Uint8(C.SDL_CONTROLLER_BUTTON_A)
		playBtn := C.Uint8(C.SDL_CONTROLLER_BUTTON_B)
		if s.swapAB {
			talkBtn, playBtn = C.SDL_CONTROLLER_BUTTON_B, C.SDL_CONTROLLER_BUTTON_A
		}
		switch bev.button {
		case C.SDL_CONTROLLER_BUTTON_DPAD_LEFT:
			if pressed {
				s.emit(EventLeft)
			}
		case C.SDL_CONTROLLER_BUTTON_DPAD_RIGHT:
			if pressed {
				s.emit(EventRight)
			}
		case C.SDL_CONTROLLER_BUTTON_DPAD_UP:
			if pressed {
				s.emit(EventUp)
			}
		case C.SDL_CONTROLLER_BUTTON_DPAD_DOWN:
			if pressed {
				s.emit(EventDown)
			}
		case talkBtn:
			if pressed {
				s.emit(EventTalkDown)
			} else {
				s.emit(EventTalkUp)
			}
		case playBtn:
			if pressed {
				s.emit(EventPlay)
			}
		case C.SDL_CONTROLLER_BUTTON_LEFTSHOULDER:
			if pressed {
				s.emit(EventClipPrev)
			}
		case C.SDL_CONTROLLER_BUTTON_RIGHTSHOULDER:
			if pressed {
				s.emit(EventClipNext)
			}
		case C.SDL_CONTROLLER_BUTTON_Y:
			if pressed {
				s.emit(EventPlayTogether)
			}
		case C.SDL_CONTROLLER_BUTTON_BACK:
			s.mu.Lock()
			var triggerQuit, triggerSetup bool
			if pressed {
				s.backHeld = true
				if s.startHeld {
					s.comboHeld = true
					triggerQuit = true
				}
			} else {
				if s.backHeld && !s.comboHeld {
					triggerSetup = true
				}
				s.backHeld = false
				if !s.startHeld {
					s.comboHeld = false
				}
			}
			s.mu.Unlock()
			if triggerQuit {
				s.emit(EventQuit)
			} else if triggerSetup {
				s.emit(EventSetup)
			}
		case C.SDL_CONTROLLER_BUTTON_START:
			s.mu.Lock()
			var triggerQuit, triggerBackground bool
			if pressed {
				s.startHeld = true
				if s.backHeld {
					s.comboHeld = true
					triggerQuit = true
				}
			} else {
				if s.startHeld && !s.comboHeld {
					triggerBackground = true
				}
				s.startHeld = false
				if !s.backHeld {
					s.comboHeld = false
				}
			}
			s.mu.Unlock()
			if triggerQuit {
				s.emit(EventQuit)
			} else if triggerBackground {
				s.emit(EventBackground)
			}
		}
	}
}

func (s *SDL2Backend) emit(k EventKind) {
	select {
	case s.events <- Event{Kind: k}:
	default:
	}
}

func (s *SDL2Backend) Present(frame *image.RGBA) error {
	if frame == nil {
		return nil
	}
	cp := image.NewRGBA(frame.Bounds())
	copy(cp.Pix, frame.Pix)
	s.mu.Lock()
	s.pending = cp
	s.dirty = true
	s.mu.Unlock()
	return nil
}

func (s *SDL2Backend) Events() <-chan Event {
	return s.events
}

func (s *SDL2Backend) Close() error {
	s.quitOnce.Do(func() {
		s.mu.Lock()
		s.quit = true
		s.mu.Unlock()
		close(s.quitCh)
	})
	return nil
}
