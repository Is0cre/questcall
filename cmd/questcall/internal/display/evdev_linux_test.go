//go:build linux && !sdl2

package display

import "testing"

func drainEvents(ch <-chan Event) []EventKind {
	var kinds []EventKind
	for {
		select {
		case ev := <-ch:
			kinds = append(kinds, ev.Kind)
		default:
			return kinds
		}
	}
}

func TestEvdevStartButtonBackgroundAndSelectStartQuitCombo(t *testing.T) {
	out := make(chan Event, 16)
	r := &evdevReader{
		out:    out,
		stopCh: make(chan struct{}),
	}

	// 1. Tapping START alone emits EventBackground on release (without quitting).
	r.handleKey(btnStart, 1)
	if got := drainEvents(out); len(got) != 0 {
		t.Fatalf("expected no event on initial START press, got %v", got)
	}
	r.handleKey(btnStart, 0)
	got := drainEvents(out)
	if len(got) != 1 || got[0] != EventBackground {
		t.Fatalf("expected [EventBackground] on START tap, got %v", got)
	}

	// 2. Tapping SELECT alone emits EventSetup on release.
	r.handleKey(btnSelect, 1)
	r.handleKey(btnSelect, 0)
	got = drainEvents(out)
	if len(got) != 1 || got[0] != EventSetup {
		t.Fatalf("expected [EventSetup] on SELECT tap, got %v", got)
	}

	// 3. SELECT + START in either press order emits only EventQuit.
	r.handleKey(btnSelect, 1)
	r.handleKey(btnStart, 1)
	r.handleKey(btnStart, 0)
	r.handleKey(btnSelect, 0)
	got = drainEvents(out)
	if len(got) != 1 || got[0] != EventQuit {
		t.Fatalf("expected only [EventQuit] on SELECT->START combo, got %v", got)
	}

	r.handleKey(btnStart, 1)
	r.handleKey(btnSelect, 1)
	r.handleKey(btnSelect, 0)
	r.handleKey(btnStart, 0)
	got = drainEvents(out)
	if len(got) != 1 || got[0] != EventQuit {
		t.Fatalf("expected only [EventQuit] on START->SELECT combo, got %v", got)
	}

	// 4. Keyboard shortcuts Backspace / H emit EventBackground.
	r.handleKey(keyBackspace, 1)
	r.handleKey(keyH, 1)
	got = drainEvents(out)
	if len(got) != 2 || got[0] != EventBackground || got[1] != EventBackground {
		t.Fatalf("expected [EventBackground, EventBackground], got %v", got)
	}
}

func TestEvdevUpDownKeysAndDpad(t *testing.T) {
	out := make(chan Event, 16)
	r := &evdevReader{
		out:    out,
		stopCh: make(chan struct{}),
	}

	r.handleKey(btnDpadUp, 1)
	r.handleKey(btnDpadDown, 1)
	r.handleKey(keyUp, 1)
	r.handleKey(keyDown, 1)
	r.handleKey(keyW, 1)
	r.handleKey(keyS, 1)
	r.handleKey(keyTab, 1)

	got := drainEvents(out)
	want := []EventKind{
		EventUp, EventDown,
		EventUp, EventDown,
		EventUp, EventDown,
		EventSetup,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}
