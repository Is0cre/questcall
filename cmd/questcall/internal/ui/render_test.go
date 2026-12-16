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
	for _, r := range []rune{'Å', 'Ä', 'Ö', 'å', 'ä', 'ö', '●', '•'} {
		if !HasGlyph(r) {
			t.Fatalf("missing glyph for %q", r)
		}
	}
}

func TestUnreadBadgesAndTopBarIndicator(t *testing.T) {
	avMom := LoadOrGenerateAvatar("Mom", "preset:fox", AvatarSize)
	avGrp := LoadOrGenerateAvatar("GROUP", "preset:group", AvatarSize)

	for _, res := range [][2]int{{1280, 720}, {640, 480}} {
		w, h := res[0], res[1]
		m := computeLayout(w, h)

		bg1 := image.NewRGBA(image.Rect(0, 0, w, h))
		bg2 := image.NewRGBA(image.Rect(0, 0, w, h))

		readContacts := []ContactView{
			{Name: "Mom", ChatID: 1, Avatar: avMom, Unread: 0},
			{Name: "GROUP", ChatID: -100, IsGroup: true, GroupCount: 2, Avatar: avGrp, Unread: 0},
		}
		unreadContacts := []ContactView{
			{Name: "Mom", ChatID: 1, Avatar: avMom, Unread: 0},
			{Name: "GROUP", ChatID: -100, IsGroup: true, GroupCount: 2, Avatar: avGrp, Unread: 3},
		}

		// Selected contact is Mom (0 unread); GROUP has 3 unread.
		base := RenderFrame(ViewState{Width: w, Height: h, Background: bg1, Contacts: readContacts, Selected: 0, WiFiOnline: true})
		withUnread := RenderFrame(ViewState{Width: w, Height: h, Background: bg2, Contacts: unreadContacts, Selected: 0, WiFiOnline: true})

		// Top-right unread pill must be visible in top bar left of the Wi-Fi dot pill (even though Selected=0 has Unread=0).
		topDiffs := 0
		for y := 14; y < 46; y++ {
			for x := w - 260; x < w-48; x++ {
				if base.RGBAAt(x, y) != withUnread.RGBAAt(x, y) {
					topDiffs++
				}
			}
		}
		if topDiffs < 200 {
			t.Fatalf("%dx%d expected visible top-bar unread pill diffs, got %d", w, h, topDiffs)
		}

		// Card 1 (GROUP) bottom strip region must show visible NEW + count badge diffs.
		cardDiffs := 0
		for y := m.stripTop; y < h; y++ {
			for x := w / 2; x < w; x++ {
				if base.RGBAAt(x, y) != withUnread.RGBAAt(x, y) {
					cardDiffs++
				}
			}
		}
		if cardDiffs < 300 {
			t.Fatalf("%dx%d expected visible GROUP unread card badge diffs, got %d", w, h, cardDiffs)
		}
	}
}

func TestClipMenuOverlayRenderingAndScroll(t *testing.T) {
	avDaddy := LoadOrGenerateAvatar("Daddy", "preset:knight", AvatarSize)
	avGrp := LoadOrGenerateAvatar("GROUP", "preset:group", AvatarSize)
	contacts := []ContactView{
		{Name: "Daddy", ChatID: 1, Avatar: avDaddy, Unread: 2, HasMessage: true, ClipIndex: 1, ClipTotal: 8},
		{Name: "GROUP", ChatID: -100, IsGroup: true, GroupCount: 2, Avatar: avGrp, Unread: 1, HasMessage: true, ClipIndex: 1, ClipTotal: 2},
	}

	now := time.Now()
	items := make([]ClipView, 8)
	for i := range items {
		sender := "Leo"
		if i%2 == 1 {
			sender = "Sam"
		}
		items[i] = ClipView{
			MessageID:   int64(100 - i),
			Index:       i + 1,
			Total:       len(items),
			Sender:      sender,
			DurationSec: 3 + i,
			ReceivedAt:  now.Add(-time.Duration(i) * 15 * time.Minute),
			Unread:      i < 2,
			Playing:     i == 6,
		}
	}

	for _, res := range [][2]int{{1280, 720}, {640, 480}} {
		w, h := res[0], res[1]
		m := computeLayout(w, h)
		bg0 := image.NewRGBA(image.Rect(0, 0, w, h))
		bg1 := image.NewRGBA(image.Rect(0, 0, w, h))
		bg2 := image.NewRGBA(image.Rect(0, 0, w, h))

		idle := RenderFrame(ViewState{
			Width:      w,
			Height:     h,
			Background: bg0,
			Contacts:   contacts,
			Selected:   0,
			WiFiOnline: true,
		})
		menuTop := RenderFrame(ViewState{
			Width:            w,
			Height:           h,
			Background:       bg1,
			Contacts:         contacts,
			Selected:         0,
			WiFiOnline:       true,
			ClipMenuOpen:     true,
			ClipMenuTitle:    "GROUP",
			ClipMenuItems:    items,
			ClipMenuSelected: 0,
		})
		menuScrolled := RenderFrame(ViewState{
			Width:            w,
			Height:           h,
			Background:       bg2,
			Contacts:         contacts,
			Selected:         0,
			WiFiOnline:       true,
			Playing:          true,
			PlayProgress:     0.4,
			ClipMenuOpen:     true,
			ClipMenuTitle:    "GROUP",
			ClipMenuItems:    items,
			ClipMenuSelected: 6,
		})

		if menuTop.Bounds() != image.Rect(0, 0, w, h) || menuScrolled.Bounds() != image.Rect(0, 0, w, h) {
			t.Fatalf("%dx%d unexpected menu bounds", w, h)
		}

		// Clip menu renders visibly in the upper overlay band (y in [42, stripTop-fadeH]) without clobbering top pills (y < 42).
		menuDiffs := 0
		for y := 42; y < m.stripTop-m.fadeH; y++ {
			for x := 0; x < w; x++ {
				if idle.RGBAAt(x, y) != menuTop.RGBAAt(x, y) {
					menuDiffs++
				}
			}
		}
		if menuDiffs < 8000 {
			t.Fatalf("%dx%d expected visible clip menu overlay diffs, got %d", w, h, menuDiffs)
		}

		// Scrolling from row 0 -> row 6 visibly shifts the selection cursor and scroll window.
		scrollDiffs := 0
		for y := 42; y < m.stripTop-m.fadeH; y++ {
			for x := 0; x < w; x++ {
				if menuTop.RGBAAt(x, y) != menuScrolled.RGBAAt(x, y) {
					scrollDiffs++
				}
			}
		}
		if scrollDiffs < 1000 {
			t.Fatalf("%dx%d expected scrolled clip menu diffs, got %d", w, h, scrollDiffs)
		}

		// Top bar status/unread pills (x >= w-260, y in [14, 38]) remain uncorrupted by the menu overlay.
		topBarDiffs := 0
		for y := 14; y < 38; y++ {
			for x := w - 260; x < w; x++ {
				if idle.RGBAAt(x, y) != menuTop.RGBAAt(x, y) {
					topBarDiffs++
				}
			}
		}
		if topBarDiffs != 0 {
			t.Fatalf("%dx%d expected top-right pills untouched by clip menu, got %d diffs", w, h, topBarDiffs)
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
