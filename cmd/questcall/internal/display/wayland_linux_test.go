//go:build linux && !sdl2

package display

import (
	"encoding/binary"
	"fmt"
	"image"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestWaylandKeyboardInputAndStrictWireIDs(t *testing.T) {
	dir := t.TempDir()
	sockName := "wayland-test-0"
	sockPath := filepath.Join(dir, sockName)

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	defer ln.Close()

	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("WAYLAND_DISPLAY", sockName)

	srvErr := make(chan error, 1)
	commitSeen := make(chan struct{}, 1)

	go func() {
		conn, err := ln.AcceptUnix()
		if err != nil {
			srvErr <- err
			return
		}
		defer conn.Close()

		var rx []byte
		var rxFDs []int
		readClientMsg := func() (uint32, uint16, []byte, []int, error) {
			var tmp [4096]byte
			var oob [256]byte
			for len(rx) < 8 {
				rn, oobn, _, _, err := conn.ReadMsgUnix(tmp[:], oob[:])
				if oobn > 0 {
					msgs, _ := syscall.ParseSocketControlMessage(oob[:oobn])
					for _, m := range msgs {
						if fds, e := syscall.ParseUnixRights(&m); e == nil {
							rxFDs = append(rxFDs, fds...)
						}
					}
				}
				if rn > 0 {
					rx = append(rx, tmp[:rn]...)
				}
				if err != nil {
					return 0, 0, nil, nil, err
				}
			}
			obj := binary.LittleEndian.Uint32(rx[0:4])
			w := binary.LittleEndian.Uint32(rx[4:8])
			op := uint16(w & 0xffff)
			sz := int(w >> 16)
			for len(rx) < sz {
				rn, oobn, _, _, err := conn.ReadMsgUnix(tmp[:], oob[:])
				if oobn > 0 {
					msgs, _ := syscall.ParseSocketControlMessage(oob[:oobn])
					for _, m := range msgs {
						if fds, e := syscall.ParseUnixRights(&m); e == nil {
							rxFDs = append(rxFDs, fds...)
						}
					}
				}
				if rn > 0 {
					rx = append(rx, tmp[:rn]...)
				}
				if err != nil {
					return 0, 0, nil, nil, err
				}
			}
			pl := make([]byte, sz-8)
			copy(pl, rx[8:sz])
			rx = rx[sz:]
			return obj, op, pl, nil, nil
		}

		sendSrvMsg := func(obj uint32, op uint16, payload []byte, fds []int) error {
			total := 8 + len(payload)
			pkt := make([]byte, total)
			binary.LittleEndian.PutUint32(pkt[0:4], obj)
			binary.LittleEndian.PutUint32(pkt[4:8], uint32(total)<<16|uint32(op))
			copy(pkt[8:], payload)
			var oob []byte
			if len(fds) > 0 {
				oob = syscall.UnixRights(fds...)
			}
			_, _, err := conn.WriteMsgUnix(pkt, oob, nil)
			return err
		}

		// Strict libwayland-server sequential ID validator
		expectedNextID := uint32(2)
		assertNewID := func(ctx string, got uint32) error {
			if got != expectedNextID {
				return fmt.Errorf("%s: non-sequential new_id=%d, expected %d", ctx, got, expectedNextID)
			}
			expectedNextID++
			return nil
		}

		// 1. wl_display.get_registry (op 1) -> id 2
		obj, op, pl, _, err := readClientMsg()
		if err != nil {
			srvErr <- err
			return
		}
		if obj != 1 || op != 1 || len(pl) < 4 {
			srvErr <- fmt.Errorf("expected get_registry, got obj=%d op=%d", obj, op)
			return
		}
		regID := binary.LittleEndian.Uint32(pl[:4])
		if err := assertNewID("get_registry", regID); err != nil {
			srvErr <- err
			return
		}

		// 2. wl_display.sync (op 0) -> id 3
		obj, op, pl, _, err = readClientMsg()
		if err != nil {
			srvErr <- err
			return
		}
		if obj != 1 || op != 0 || len(pl) < 4 {
			srvErr <- fmt.Errorf("expected sync, got obj=%d op=%d", obj, op)
			return
		}
		syncID := binary.LittleEndian.Uint32(pl[:4])
		if err := assertNewID("sync", syncID); err != nil {
			srvErr <- err
			return
		}

		emitGlobal := func(name uint32, iface string, ver uint32) error {
			var g []byte
			g = binary.LittleEndian.AppendUint32(g, name)
			g = append(g, encodeString(iface)...)
			g = binary.LittleEndian.AppendUint32(g, ver)
			return sendSrvMsg(regID, 0, g, nil)
		}
		_ = emitGlobal(1, "wl_compositor", 4)
		_ = emitGlobal(2, "wl_shm", 1)
		_ = emitGlobal(3, "xdg_wm_base", 2)
		_ = emitGlobal(4, "wl_seat", 5)
		_ = sendSrvMsg(syncID, 0, uint32Args(1), nil)

		var compID, shmID, xdgID, seatID, surfID, xdgSurfID, poolID uint32
		for {
			obj, op, pl, _, err := readClientMsg()
			if err != nil {
				srvErr <- err
				return
			}
			switch {
			case obj == regID && op == 0:
				_, iface, n := decodeRegistryGlobal(pl)
				_ = n
				// new_id is the final uint32 of wl_registry.bind
				newID := binary.LittleEndian.Uint32(pl[len(pl)-4:])
				if err := assertNewID("bind "+iface, newID); err != nil {
					srvErr <- err
					return
				}
				switch iface {
				case "wl_compositor":
					compID = newID
				case "wl_shm":
					shmID = newID
				case "xdg_wm_base":
					xdgID = newID
				case "wl_seat":
					seatID = newID
				}
			case obj == compID && op == 0:
				surfID = binary.LittleEndian.Uint32(pl[:4])
				if err := assertNewID("create_surface", surfID); err != nil {
					srvErr <- err
					return
				}
			case obj == xdgID && op == 2:
				xdgSurfID = binary.LittleEndian.Uint32(pl[:4])
				if err := assertNewID("get_xdg_surface", xdgSurfID); err != nil {
					srvErr <- err
					return
				}
			case obj == xdgSurfID && op == 1:
				tlID := binary.LittleEndian.Uint32(pl[:4])
				if err := assertNewID("get_toplevel", tlID); err != nil {
					srvErr <- err
					return
				}
			case obj == shmID && op == 0:
				poolID = binary.LittleEndian.Uint32(pl[:4])
				if err := assertNewID("create_pool", poolID); err != nil {
					srvErr <- err
					return
				}
				poolSize := int64(binary.LittleEndian.Uint32(pl[4:8]))
				if len(rxFDs) != 1 {
					srvErr <- fmt.Errorf("create_pool expected 1 fd, got %d", len(rxFDs))
					return
				}
				poolFD := rxFDs[0]
				rxFDs = rxFDs[1:]
				var st syscall.Stat_t
				if err := syscall.Fstat(poolFD, &st); err != nil {
					_ = syscall.Close(poolFD)
					srvErr <- fmt.Errorf("fstat shm fd: %w", err)
					return
				}
				_ = syscall.Close(poolFD)
				if st.Size != poolSize || poolSize != 1280*720*4 {
					srvErr <- fmt.Errorf("shm fd size=%d poolSize=%d want=%d", st.Size, poolSize, 1280*720*4)
					return
				}
			case obj == poolID && op == 0:
				bufID := binary.LittleEndian.Uint32(pl[:4])
				if err := assertNewID("create_buffer", bufID); err != nil {
					srvErr <- err
					return
				}
				goto configured
			}
		}

	configured:
		// Configure xdg_surface and advertise keyboard capability on wl_seat
		_ = sendSrvMsg(xdgSurfID, 0, uint32Args(100), nil)
		_ = sendSrvMsg(seatID, 0, uint32Args(wlSeatCapabilityKeybd), nil)

		var kbID uint32
		for {
			obj, op, pl, _, err := readClientMsg()
			if err != nil {
				srvErr <- err
				return
			}
			if obj == seatID && op == 1 {
				kbID = binary.LittleEndian.Uint32(pl[:4])
				if err := assertNewID("get_keyboard", kbID); err != nil {
					srvErr <- err
					return
				}
				break
			}
		}

		// Send wl_keyboard.keymap with an actual pipe FD to test SCM_RIGHTS cleanup
		pr, pw, err := os.Pipe()
		if err == nil {
			_ = sendSrvMsg(kbID, 0, uint32Args(1, 0), []int{int(pr.Fd())})
			pr.Close()
			pw.Close()
		}

		sendKey := func(key, state uint32) {
			_ = sendSrvMsg(kbID, 3, uint32Args(1, 10, key, state), nil)
		}
		sendKey(keyLeft, wlKeyStatePressed)
		sendKey(keyRight, wlKeyStatePressed)
		sendKey(keySpace, wlKeyStatePressed)
		sendKey(keySpace, wlKeyStateReleased)
		sendKey(keyEnter, wlKeyStatePressed)
		sendKey(keyM, wlKeyStatePressed)
		sendKey(keyEsc, wlKeyStatePressed)

		// Drain frame attach/damage/commit from wb.Present()
		for {
			obj, op, _, _, err := readClientMsg()
			if err != nil {
				break
			}
			if obj == surfID && op == 6 {
				select {
				case commitSeen <- struct{}{}:
				default:
				}
				break
			}
		}
		srvErr <- nil
	}()

	wb, err := NewWaylandBackend(1280, 720, "QuestCall")
	if err != nil {
		select {
		case se := <-srvErr:
			t.Fatalf("NewWaylandBackend: %v (server err: %v)", err, se)
		default:
			t.Fatalf("NewWaylandBackend: %v", err)
		}
	}
	defer wb.Close()

	frame := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	if err := wb.Present(frame); err != nil {
		t.Fatalf("Present: %v", err)
	}

	want := []EventKind{
		EventLeft,
		EventRight,
		EventTalkDown,
		EventTalkUp,
		EventPlay,
		EventMockIncoming,
		EventQuit,
	}
	for i, w := range want {
		select {
		case ev := <-wb.Events():
			if ev.Kind != w {
				t.Fatalf("event[%d] = %v, want %v", i, ev.Kind, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for event[%d] (%v)", i, w)
		}
	}

	select {
	case <-commitSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for wl_surface.commit from Present()")
	}

	if err := <-srvErr; err != nil {
		t.Fatalf("mock wayland server error: %v", err)
	}
}

func TestOpenBackendWaylandUnavailableNoPanic(t *testing.T) {
	// Ensure nil receiver safety on WaylandBackend and FBDevBackend
	var nilWB *WaylandBackend
	if nilWB.Events() != nil {
		t.Fatal("expected nil (*WaylandBackend).Events() to return nil")
	}
	if err := nilWB.Close(); err != nil {
		t.Fatalf("nil (*WaylandBackend).Close: %v", err)
	}
	var nilFB *FBDevBackend
	if nilFB.Events() != nil {
		t.Fatal("expected nil (*FBDevBackend).Events() to return nil")
	}

	// Missing XDG_RUNTIME_DIR and missing Wayland socket must not trigger typed-nil panic
	t.Setenv("WAYLAND_DISPLAY", "nonexistent-wayland-socket")
	t.Setenv("XDG_RUNTIME_DIR", "")
	be, err := OpenBackend("auto", false, false, false)
	if err == nil && be != nil {
		_ = be.Close()
	}

	// Non-empty XDG_RUNTIME_DIR pointing to missing socket must also return clean error (or fbdev)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	be, err = OpenBackend("auto", false, false, false)
	if err == nil && be != nil {
		_ = be.Close()
	}
}

func TestAllocSharedMemAndTempFallback(t *testing.T) {
	f, data, err := allocSharedMem(4096)
	if err != nil {
		t.Fatalf("allocSharedMem: %v", err)
	}
	data[0] = 0xAB
	data[4095] = 0xCD
	_ = syscall.Munmap(data)
	_ = f.Close()

	tmp, err := createTempSHMFile()
	if err != nil {
		t.Fatalf("createTempSHMFile: %v", err)
	}
	if err := tmp.Truncate(4096); err != nil {
		tmp.Close()
		t.Fatalf("Truncate: %v", err)
	}
	_ = tmp.Close()
}
