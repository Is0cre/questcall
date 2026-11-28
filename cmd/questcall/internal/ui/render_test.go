package ui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSwedishGlyphsPresent(t *testing.T) {
	for _, r := range []rune{'Å', 'Ä', 'Ö', 'å', 'ä', 'ö'} {
		if !HasGlyph(r) {
			t.Fatalf("missing glyph for %q", r)
		}
	}
}

func TestAvatarLoadAndPresets(t *testing.T) {
	for _, id := range PresetAvatars() {
		av := LoadOrGenerateAvatar("Mira", "preset:"+id, AvatarSize)
		if av.Bounds() != image.Rect(0, 0, AvatarSize, AvatarSize) {
			t.Fatalf("preset %q bounds = %v", id, av.Bounds())
		}
	}

	fallback := LoadOrGenerateAvatar("Åsa", "", AvatarSize)
	if fallback.Bounds() != image.Rect(0, 0, AvatarSize, AvatarSize) {
		t.Fatalf("unexpected fallback bounds: %v", fallback.Bounds())
	}

	pngPath := filepath.Join(t.TempDir(), "avatar.png")
	src := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			src.SetRGBA(x, y, color.RGBA{200, 100, 50, 255})
		}
	}
	f, err := os.Create(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, src); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	loaded := LoadOrGenerateAvatar("Daddy", pngPath, AvatarSize)
	if loaded.Bounds() != image.Rect(0, 0, AvatarSize, AvatarSize) {
		t.Fatalf("unexpected loaded avatar bounds: %v", loaded.Bounds())
	}
	center := loaded.RGBAAt(AvatarSize/2, AvatarSize/2)
	if center.R != 200 || center.G != 100 || center.B != 50 {
		t.Fatalf("unexpected avatar center pixel: %+v", center)
	}
}

func TestRenderFrameStatesAndResolutions(t *testing.T) {
	contacts := []ContactView{
		{Name: "Daddy", ChatID: 1, Avatar: LoadOrGenerateAvatar("Daddy", "preset:knight", AvatarSize), Unread: 2, HasMessage: true, ClipIndex: 3, ClipTotal: 10},
		{Name: "Alex", PublicKey: "abcd", IsHandheld: true, Presence: "LAN", Avatar: LoadOrGenerateAvatar("Alex", "preset:astronaut", AvatarSize), Unread: 1, HasMessage: true, ClipIndex: 1, ClipTotal: 4},
		{Name: "Sam", PublicKey: "ef01", IsHandheld: true, Presence: "MESH", Avatar: LoadOrGenerateAvatar("Sam", "preset:robot", AvatarSize)},
		{Name: "Mom", ChatID: 2, Avatar: LoadOrGenerateAvatar("Mom", "preset:fox", AvatarSize)},
	}

	for _, res := range [][2]int{{1280, 720}, {640, 480}} {
		w, h := res[0], res[1]
		idle := RenderFrame(ViewState{Width: w, Height: h, Contacts: contacts, Selected: 1, WiFiOnline: true, QueuedCount: 1, Toast: "READY"})
		rec := RenderFrame(ViewState{Width: w, Height: h, Contacts: contacts, Selected: 0, Recording: true, RecLevel: 0.7, RecElapsed: 3 * time.Second, WiFiOnline: false})
		play := RenderFrame(ViewState{Width: w, Height: h, Contacts: contacts, Selected: 0, Playing: true, PlayProgress: 0.5, WiFiOnline: true})
		netplay := RenderFrame(ViewState{Width: w, Height: h, Contacts: contacts, Selected: 1, WiFiOnline: true, NetplayActive: true, NetplayPeer: "Alex", NetplayAddr: "127.0.0.1:55435"})
		qr, err := EncodeQR("http://192.168.1.50:8080")
		if err != nil {
			t.Fatal(err)
		}
		setup := RenderFrame(ViewState{Width: w, Height: h, WiFiOnline: true, SetupMode: true, SetupURL: "http://192.168.1.50:8080", SetupPIN: "4821", SetupIPv6: "201:7f12:abcd:4321:90ef:1122:3344:5566", SetupQR: qr})

		for name, f := range map[string]*image.RGBA{"idle": idle, "rec": rec, "play": play, "netplay": netplay, "setup": setup} {
			if f.Bounds() != image.Rect(0, 0, w, h) {
				t.Fatalf("%dx%d %s frame bounds = %v", w, h, name, f.Bounds())
			}
		}
		diffs := 0
		for i := 0; i < len(idle.Pix); i += 4 {
			if idle.Pix[i] != rec.Pix[i] || idle.Pix[i+1] != rec.Pix[i+1] || idle.Pix[i+2] != rec.Pix[i+2] {
				diffs++
			}
		}
		if diffs < 2500 {
			t.Fatalf("%dx%d expected recording frame to differ visibly from idle, got %d", w, h, diffs)
		}
	}
}

func TestUpperSplashUncluttered(t *testing.T) {
	bg := image.NewRGBA(image.Rect(0, 0, ScreenWidth, ScreenHeight))
	for y := 0; y < ScreenHeight; y++ {
		for x := 0; x < ScreenWidth; x++ {
			bg.SetRGBA(x, y, color.RGBA{0x12, 0x34, 0x56, 0xFF})
		}
	}
	contacts := []ContactView{
		{Name: "Åsa", ChatID: 1, Avatar: LoadOrGenerateAvatar("Åsa", "", AvatarSize), Unread: 1},
	}
	frame := RenderFrame(ViewState{
		Background: bg,
		Contacts:   contacts,
		Selected:   0,
		WiFiOnline: true,
	})
	for y := 0; y < 480; y += 8 {
		for x := 0; x < 1000; x += 8 {
			c := frame.RGBAAt(x, y)
			if c.R != 0x12 || c.G != 0x34 || c.B != 0x56 {
				t.Fatalf("unexpected HUD pixel at (%d,%d): %+v", x, y, c)
			}
		}
	}
}

func TestRecordingLayoutNoOverlap(t *testing.T) {
	for _, res := range [][2]int{{1280, 720}, {640, 480}} {
		w, h := res[0], res[1]
		m := computeLayout(w, h)
		bg := image.NewRGBA(image.Rect(0, 0, w, h))
		wf := make([]float32, WaveformBars)
		peaks := make([]float32, WaveformBars)
		for i := range wf {
			if i%5 == 0 {
				wf[i] = 0.01
				peaks[i] = 0.15
			} else {
				wf[i] = float32(0.2 + 0.75*float64(i%7)/6.0)
				peaks[i] = wf[i] + 0.08
			}
		}
		contacts := []ContactView{
			{Name: "GrandmaLongName", ChatID: 1, Avatar: LoadOrGenerateAvatar("Grandma", "", AvatarSize)},
		}
		frame := RenderFrame(ViewState{
			Width:       w,
			Height:      h,
			Background:  bg,
			Contacts:    contacts,
			Selected:    0,
			Recording:   true,
			RecLevel:    0.85,
			RecWaveform: wf,
			RecPeaks:    peaks,
			RecElapsed:  125 * time.Second,
		})

		gutterStart, gutterEnd := 432, 456
		if m.compact {
			gutterStart, gutterEnd = 258, 278
		}
		baseGutter := frame.RGBAAt((gutterStart+gutterEnd)/2, m.stripTop+2)
		for y := m.stripTop + 10; y < h-10; y += 4 {
			for x := gutterStart; x <= gutterEnd; x += 2 {
				c := frame.RGBAAt(x, y)
				if c != baseGutter {
					t.Fatalf("%dx%d overlap detected in gutter at (%d,%d): got %+v, want %+v", w, h, x, y, c, baseGutter)
				}
			}
		}
	}
}
