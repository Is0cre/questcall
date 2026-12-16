//go:build linux && !sdl2

package display

import (
	"encoding/binary"
	"fmt"
	"image"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
)

const (
	wlDisplayID = uint32(1)

	wlShmFormatXRGB8888   = uint32(1)
	wlSeatCapabilityKeybd = uint32(2)
	wlKeyStateReleased    = uint32(0)
	wlKeyStatePressed     = uint32(1)
	wlKeyLeftBrace        = uint32(26)
	wlKeyRightBrace       = uint32(27)
	wlKeyPageUp           = uint32(104)
	wlKeyPageDown         = uint32(109)
)

// WaylandBackend is a pure-Go Wayland SHM fullscreen client with native wl_keyboard input.
type WaylandBackend struct {
	conn       *net.UnixConn
	width      int
	height     int
	shmData    []byte
	shmFile    *os.File
	events     chan Event
	mu         sync.Mutex
	closed     bool
	writeMu    sync.Mutex
	nextID     uint32
	configDone chan struct{}
	closeOnce  sync.Once
	rxBuf      []byte

	registryID     uint32
	syncCallbackID uint32
	compositorID   uint32
	shmID          uint32
	xdgWmBaseID    uint32
	seatID         uint32
	surfaceID      uint32
	xdgSurfaceID   uint32
	xdgToplevelID  uint32
	shmPoolID      uint32
	bufferID       uint32
	keyboardID     uint32

	talkHeld   bool
	initErr    error
	configured bool
}

// NewWaylandBackend connects to the active Wayland compositor and opens a fullscreen 1280x720 window.
func NewWaylandBackend(width, height int, title string) (*WaylandBackend, error) {
	sockPath, err := resolveWaylandSocket()
	if err != nil {
		return nil, err
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("connect wayland %q: %w", sockPath, err)
	}

	wb := &WaylandBackend{
		conn:       conn,
		width:      width,
		height:     height,
		nextID:     wlDisplayID,
		events:     make(chan Event, 64),
		configDone: make(chan struct{}),
	}

	if err := wb.initProtocol(title); err != nil {
		_ = wb.Close()
		return nil, err
	}
	return wb, nil
}

func resolveWaylandSocket() (string, error) {
	wlDisp := os.Getenv("WAYLAND_DISPLAY")
	if wlDisp == "" {
		return "", fmt.Errorf("WAYLAND_DISPLAY not set")
	}
	if filepath.IsAbs(wlDisp) {
		return wlDisp, nil
	}

	var dirs []string
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		dirs = append(dirs, xdg)
	}
	dirs = append(dirs, fmt.Sprintf("/run/user/%d", os.Getuid()), "/var/run/0-runtime-dir")

	var fallback string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, wlDisp)
		if fallback == "" {
			fallback = cand
		}
		if _, err := os.Stat(cand); err == nil {
			return cand, nil
		}
	}
	if fallback == "" {
		return "", fmt.Errorf("no runtime dir for WAYLAND_DISPLAY %q", wlDisp)
	}
	return fallback, nil
}

func (wb *WaylandBackend) allocIDLocked() uint32 {
	wb.nextID++
	return wb.nextID
}

func (wb *WaylandBackend) initProtocol(title string) error {
	var err error
	// wl_display.get_registry (op 1) -> new_id
	if wb.registryID, err = wb.allocAndSend(wlDisplayID, 1, func(id uint32) []byte {
		return uint32Args(id)
	}, nil); err != nil {
		return err
	}
	// wl_display.sync (op 0) -> new_id
	if wb.syncCallbackID, err = wb.allocAndSend(wlDisplayID, 0, func(id uint32) []byte {
		return uint32Args(id)
	}, nil); err != nil {
		return err
	}

	var compName, compVer, shmName, shmVer, xdgName, xdgVer, seatName, seatVer uint32
	var gotComp, gotShm, gotXdg, gotSeat bool
	synced := false

	for !synced {
		objID, op, payload, err := wb.readMsg()
		if err != nil {
			return err
		}
		switch {
		case objID == wlDisplayID && op == 0:
			return wb.decodeDisplayError(payload)
		case objID == wb.registryID && op == 0:
			name, iface, ver := decodeRegistryGlobal(payload)
			switch iface {
			case "wl_compositor":
				compName, compVer, gotComp = name, minU32(ver, 4), true
			case "wl_shm":
				shmName, shmVer, gotShm = name, 1, true
			case "xdg_wm_base":
				xdgName, xdgVer, gotXdg = name, minU32(ver, 2), true
			case "wl_seat":
				seatName, seatVer, gotSeat = name, minU32(ver, 5), true
			}
		case objID == wb.syncCallbackID && op == 0:
			synced = true
		}
	}

	if !gotComp || !gotShm || !gotXdg {
		return fmt.Errorf("wayland missing globals (compositor=%v shm=%v xdg_wm_base=%v)", gotComp, gotShm, gotXdg)
	}

	if wb.compositorID, err = wb.bindGlobal(compName, "wl_compositor", compVer); err != nil {
		return err
	}
	if wb.shmID, err = wb.bindGlobal(shmName, "wl_shm", shmVer); err != nil {
		return err
	}
	if wb.xdgWmBaseID, err = wb.bindGlobal(xdgName, "xdg_wm_base", xdgVer); err != nil {
		return err
	}
	if gotSeat {
		if wb.seatID, err = wb.bindGlobal(seatName, "wl_seat", seatVer); err != nil {
			return err
		}
	}

	// wl_compositor.create_surface (op 0)
	if wb.surfaceID, err = wb.allocAndSend(wb.compositorID, 0, func(id uint32) []byte {
		return uint32Args(id)
	}, nil); err != nil {
		return err
	}
	// xdg_wm_base.get_xdg_surface (op 2): new_id, surface
	if wb.xdgSurfaceID, err = wb.allocAndSend(wb.xdgWmBaseID, 2, func(id uint32) []byte {
		return uint32Args(id, wb.surfaceID)
	}, nil); err != nil {
		return err
	}
	// xdg_surface.get_toplevel (op 1): new_id
	if wb.xdgToplevelID, err = wb.allocAndSend(wb.xdgSurfaceID, 1, func(id uint32) []byte {
		return uint32Args(id)
	}, nil); err != nil {
		return err
	}
	// xdg_toplevel.set_title (op 2)
	if err := wb.sendMsg(wb.xdgToplevelID, 2, encodeString(title), nil); err != nil {
		return err
	}
	// xdg_toplevel.set_app_id (op 3)
	if err := wb.sendMsg(wb.xdgToplevelID, 3, encodeString("questcall"), nil); err != nil {
		return err
	}
	// xdg_toplevel.set_fullscreen (op 11) -> output 0
	if err := wb.sendMsg(wb.xdgToplevelID, 11, uint32Args(0), nil); err != nil {
		return err
	}
	// wl_surface.commit (op 6)
	if err := wb.sendMsg(wb.surfaceID, 6, nil, nil); err != nil {
		return err
	}

	// Allocate SHM buffer
	size := wb.width * wb.height * 4
	f, data, err := allocSharedMem(size)
	if err != nil {
		return err
	}
	wb.shmFile = f
	wb.shmData = data

	// wl_shm.create_pool (op 0): new_id, fd (oob), size
	if wb.shmPoolID, err = wb.allocAndSend(wb.shmID, 0, func(id uint32) []byte {
		return uint32Args(id, uint32(size))
	}, []int{int(f.Fd())}); err != nil {
		return err
	}
	// wl_shm_pool.create_buffer (op 0): new_id, offset, width, height, stride, format
	if wb.bufferID, err = wb.allocAndSend(wb.shmPoolID, 0, func(id uint32) []byte {
		return uint32Args(
			id,
			0,
			uint32(wb.width),
			uint32(wb.height),
			uint32(wb.width*4),
			wlShmFormatXRGB8888,
		)
	}, nil); err != nil {
		return err
	}

	go wb.readLoop()
	<-wb.configDone
	wb.mu.Lock()
	initErr := wb.initErr
	wb.mu.Unlock()
	if initErr != nil {
		return initErr
	}
	return nil
}

func (wb *WaylandBackend) readLoop() {
	var once sync.Once
	markConfigured := func() {
		wb.mu.Lock()
		wb.configured = true
		wb.mu.Unlock()
		once.Do(func() { close(wb.configDone) })
	}
	defer func() {
		once.Do(func() { close(wb.configDone) })
	}()

	for {
		objID, op, payload, err := wb.readMsg()
		if err != nil {
			wb.mu.Lock()
			if !wb.configured && wb.initErr == nil && !wb.closed {
				wb.initErr = err
			}
			wb.mu.Unlock()
			return
		}
		switch {
		case objID == wlDisplayID && op == 0:
			dispErr := wb.decodeDisplayError(payload)
			wb.mu.Lock()
			if !wb.configured && wb.initErr == nil {
				wb.initErr = dispErr
			}
			wb.mu.Unlock()
			wb.emitEvent(EventQuit)
			return
		case objID == wb.xdgWmBaseID && op == 0 && len(payload) >= 4:
			serial := binary.LittleEndian.Uint32(payload[:4])
			_ = wb.sendMsg(wb.xdgWmBaseID, 3, uint32Args(serial), nil) // pong
		case objID == wb.xdgSurfaceID && op == 0 && len(payload) >= 4:
			serial := binary.LittleEndian.Uint32(payload[:4])
			_ = wb.sendMsg(wb.xdgSurfaceID, 4, uint32Args(serial), nil) // ack_configure
			markConfigured()
		case objID == wb.xdgToplevelID && op == 1:
			wb.emitEvent(EventQuit)
			return
		case wb.seatID != 0 && objID == wb.seatID && op == 0 && len(payload) >= 4:
			caps := binary.LittleEndian.Uint32(payload[:4])
			if (caps&wlSeatCapabilityKeybd) != 0 && wb.keyboardID == 0 {
				kbID, kbErr := wb.allocAndSend(wb.seatID, 1, func(id uint32) []byte {
					return uint32Args(id)
				}, nil)
				if kbErr == nil {
					wb.keyboardID = kbID
				}
			}
		case wb.keyboardID != 0 && objID == wb.keyboardID && op == 2:
			// wl_keyboard.leave: release held talk key cleanly on focus loss
			if wb.talkHeld {
				wb.talkHeld = false
				wb.emitEvent(EventTalkUp)
			}
		case wb.keyboardID != 0 && objID == wb.keyboardID && op == 3 && len(payload) >= 16:
			key := binary.LittleEndian.Uint32(payload[8:12])
			state := binary.LittleEndian.Uint32(payload[12:16])
			wb.handleWaylandKey(key, state)
		}
	}
}

func (wb *WaylandBackend) handleWaylandKey(key, state uint32) {
	switch key {
	case keyLeft:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventLeft)
		}
	case keyRight:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventRight)
		}
	case keyUp, keyW:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventUp)
		}
	case keyDown, keyS:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventDown)
		}
	case keyA, keySpace:
		if state == wlKeyStatePressed && !wb.talkHeld {
			wb.talkHeld = true
			wb.emitEvent(EventTalkDown)
		} else if state == wlKeyStateReleased && wb.talkHeld {
			wb.talkHeld = false
			wb.emitEvent(EventTalkUp)
		}
	case keyB, keyEnter:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventPlay)
		}
	case wlKeyLeftBrace, wlKeyPageUp:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventClipPrev)
		}
	case wlKeyRightBrace, wlKeyPageDown:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventClipNext)
		}
	case keyY:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventPlayTogether)
		}
	case keyTab:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventSetup)
		}
	case keyM:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventMockIncoming)
		}
	case keyBackspace, keyH:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventBackground)
		}
	case keyEsc, keyQ:
		if state == wlKeyStatePressed {
			wb.emitEvent(EventQuit)
		}
	}
}

func (wb *WaylandBackend) ScreenSize() (int, int) {
	if wb == nil {
		return 0, 0
	}
	return wb.width, wb.height
}

func (wb *WaylandBackend) emitEvent(kind EventKind) {
	wb.mu.Lock()
	closed := wb.closed
	wb.mu.Unlock()
	if !closed {
		select {
		case wb.events <- Event{Kind: kind}:
		default:
		}
	}
}

func (wb *WaylandBackend) Present(frame *image.RGBA) error {
	if wb == nil || frame == nil || len(wb.shmData) < wb.width*wb.height*4 {
		return nil
	}
	rgbaToXRGB8888(wb.shmData, frame, wb.width, wb.height)

	// wl_surface.attach (op 1): buffer, x, y
	if err := wb.sendMsg(wb.surfaceID, 1, uint32Args(wb.bufferID, 0, 0), nil); err != nil {
		return err
	}
	// wl_surface.damage (op 2): x, y, width, height
	if err := wb.sendMsg(wb.surfaceID, 2, uint32Args(0, 0, uint32(wb.width), uint32(wb.height)), nil); err != nil {
		return err
	}
	// wl_surface.commit (op 6)
	return wb.sendMsg(wb.surfaceID, 6, nil, nil)
}

func (wb *WaylandBackend) Events() <-chan Event {
	if wb == nil {
		return nil
	}
	return wb.events
}

func (wb *WaylandBackend) Close() error {
	if wb == nil {
		return nil
	}
	wb.closeOnce.Do(func() {
		wb.mu.Lock()
		wb.closed = true
		wb.mu.Unlock()
		if wb.shmData != nil {
			_ = syscall.Munmap(wb.shmData)
			wb.shmData = nil
		}
		if wb.shmFile != nil {
			_ = wb.shmFile.Close()
			wb.shmFile = nil
		}
		if wb.conn != nil {
			_ = wb.conn.Close()
		}
		close(wb.events)
	})
	return nil
}

func (wb *WaylandBackend) bindGlobal(name uint32, iface string, version uint32) (uint32, error) {
	return wb.allocAndSend(wb.registryID, 0, func(id uint32) []byte {
		var buf []byte
		buf = binary.LittleEndian.AppendUint32(buf, name)
		buf = append(buf, encodeString(iface)...)
		buf = binary.LittleEndian.AppendUint32(buf, version)
		buf = binary.LittleEndian.AppendUint32(buf, id)
		return buf
	}, nil)
}

func (wb *WaylandBackend) allocAndSend(objID uint32, op uint16, buildPayload func(newID uint32) []byte, fds []int) (uint32, error) {
	wb.writeMu.Lock()
	defer wb.writeMu.Unlock()
	newID := wb.allocIDLocked()
	payload := buildPayload(newID)
	if err := wb.sendMsgLocked(objID, op, payload, fds); err != nil {
		return 0, err
	}
	return newID, nil
}

func (wb *WaylandBackend) sendMsg(objID uint32, op uint16, payload []byte, fds []int) error {
	wb.writeMu.Lock()
	defer wb.writeMu.Unlock()
	return wb.sendMsgLocked(objID, op, payload, fds)
}

func (wb *WaylandBackend) sendMsgLocked(objID uint32, op uint16, payload []byte, fds []int) error {
	total := 8 + len(payload)
	pkt := make([]byte, total)
	binary.LittleEndian.PutUint32(pkt[0:4], objID)
	binary.LittleEndian.PutUint32(pkt[4:8], uint32(total)<<16|uint32(op))
	copy(pkt[8:], payload)

	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}

	_, _, err := wb.conn.WriteMsgUnix(pkt, oob, nil)
	if err != nil {
		if dispErr := wb.peekDisplayError(); dispErr != nil {
			return fmt.Errorf("%w (%v)", err, dispErr)
		}
	}
	return err
}

func (wb *WaylandBackend) peekDisplayError() error {
	if wb.conn == nil {
		return nil
	}
	_ = wb.conn.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
	defer func() { _ = wb.conn.SetReadDeadline(time.Time{}) }()
	for i := 0; i < 4; i++ {
		objID, op, payload, err := wb.readMsg()
		if err != nil {
			return nil
		}
		if objID == wlDisplayID && op == 0 {
			return wb.decodeDisplayError(payload)
		}
	}
	return nil
}

func (wb *WaylandBackend) ensureBytes(n int) error {
	var tmp [4096]byte
	var oob [256]byte
	for len(wb.rxBuf) < n {
		rn, oobn, _, _, err := wb.conn.ReadMsgUnix(tmp[:], oob[:])
		if oobn > 0 {
			closeReceivedFDs(oob[:oobn])
		}
		if rn > 0 {
			wb.rxBuf = append(wb.rxBuf, tmp[:rn]...)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func closeReceivedFDs(oob []byte) {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return
	}
	for _, m := range msgs {
		fds, err := syscall.ParseUnixRights(&m)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			_ = syscall.Close(fd)
		}
	}
}

func (wb *WaylandBackend) readMsg() (uint32, uint16, []byte, error) {
	if err := wb.ensureBytes(8); err != nil {
		return 0, 0, nil, err
	}
	objID := binary.LittleEndian.Uint32(wb.rxBuf[0:4])
	word := binary.LittleEndian.Uint32(wb.rxBuf[4:8])
	op := uint16(word & 0xffff)
	size := int(word >> 16)
	if size < 8 {
		return 0, 0, nil, fmt.Errorf("invalid wayland msg size %d", size)
	}
	if err := wb.ensureBytes(size); err != nil {
		return 0, 0, nil, err
	}
	payload := make([]byte, size-8)
	copy(payload, wb.rxBuf[8:size])
	wb.rxBuf = wb.rxBuf[size:]
	return objID, op, payload, nil
}

func (wb *WaylandBackend) decodeDisplayError(payload []byte) error {
	if len(payload) < 12 {
		return fmt.Errorf("wayland display error")
	}
	obj := binary.LittleEndian.Uint32(payload[0:4])
	code := binary.LittleEndian.Uint32(payload[4:8])
	msg, _ := decodeString(payload[8:])
	return fmt.Errorf("wayland error obj=%d code=%d: %s", obj, code, msg)
}

func uint32Args(vals ...uint32) []byte {
	buf := make([]byte, 0, len(vals)*4)
	for _, v := range vals {
		buf = binary.LittleEndian.AppendUint32(buf, v)
	}
	return buf
}

func encodeString(s string) []byte {
	rawLen := len(s) + 1
	padded := (rawLen + 3) &^ 3
	buf := make([]byte, 4+padded)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(rawLen))
	copy(buf[4:], s)
	return buf
}

func decodeString(b []byte) (string, int) {
	if len(b) < 4 {
		return "", 0
	}
	rawLen := int(binary.LittleEndian.Uint32(b[0:4]))
	if rawLen <= 0 || 4+rawLen > len(b) {
		return "", 4
	}
	padded := (rawLen + 3) &^ 3
	s := string(b[4 : 4+rawLen-1])
	return s, 4 + padded
}

func decodeRegistryGlobal(b []byte) (uint32, string, uint32) {
	if len(b) < 8 {
		return 0, "", 0
	}
	name := binary.LittleEndian.Uint32(b[0:4])
	iface, n := decodeString(b[4:])
	off := 4 + n
	var ver uint32
	if off+4 <= len(b) {
		ver = binary.LittleEndian.Uint32(b[off : off+4])
	}
	return name, iface, ver
}

func minU32(a, b uint32) uint32 {
	if a < b {
		return a
	}
	return b
}

func allocSharedMem(size int) (*os.File, []byte, error) {
	var fd int = -1
	var sysNo uintptr
	switch runtime.GOARCH {
	case "arm64":
		sysNo = 279
	case "amd64":
		sysNo = 319
	}
	if sysNo != 0 {
		nameBytes := append([]byte("questcall-shm"), 0)
		const mfdCloexec = 1
		r1, _, errno := syscall.Syscall(sysNo, uintptr(unsafeBytePtr(&nameBytes[0])), uintptr(mfdCloexec), 0)
		runtime.KeepAlive(nameBytes)
		if errno == 0 {
			fd = int(r1)
		}
	}

	var f *os.File
	if fd >= 0 {
		f = os.NewFile(uintptr(fd), "questcall-shm")
	} else {
		tmp, err := createTempSHMFile()
		if err != nil {
			return nil, nil, err
		}
		f = tmp
	}

	if err := f.Truncate(int64(size)); err != nil {
		f.Close()
		return nil, nil, err
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, data, nil
}

func createTempSHMFile() (*os.File, error) {
	var dirs []string
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		dirs = append(dirs, xdg)
	}
	dirs = append(dirs, "/dev/shm", os.TempDir())

	var lastErr error
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		tmp, err := os.CreateTemp(dir, "questcall-shm-*")
		if err != nil {
			lastErr = err
			continue
		}
		_ = os.Remove(tmp.Name())
		return tmp, nil
	}
	return nil, fmt.Errorf("create shm temp file: %w", lastErr)
}

func rgbaToXRGB8888(dst []byte, src *image.RGBA, w, h int) {
	sb := src.Bounds()
	for y := 0; y < h; y++ {
		sy := sb.Min.Y + y
		rowOff := y * w * 4
		if sy >= sb.Max.Y {
			continue
		}
		for x := 0; x < w; x++ {
			sx := sb.Min.X + x
			if sx >= sb.Max.X {
				continue
			}
			sOff := (sy-sb.Min.Y)*src.Stride + (sx-sb.Min.X)*4
			dOff := rowOff + x*4
			dst[dOff+0] = src.Pix[sOff+2] // B
			dst[dOff+1] = src.Pix[sOff+1] // G
			dst[dOff+2] = src.Pix[sOff+0] // R
			dst[dOff+3] = 0xFF
		}
	}
}
