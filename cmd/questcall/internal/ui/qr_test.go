package ui

import (
	"image"
	"strings"
	"testing"
)

func TestEncodeQRGeometryAndRender(t *testing.T) {
	urlQR, err := EncodeQR("http://192.168.1.42:8080")
	if err != nil {
		t.Fatalf("EncodeQR url: %v", err)
	}
	if urlQR.Version < 2 || urlQR.Size != urlQR.Version*4+17 {
		t.Fatalf("unexpected QR version/size: v=%d size=%d", urlQR.Version, urlQR.Size)
	}

	// Verify 7x7 finder corners
	n := urlQR.Size
	for _, orig := range [][2]int{{0, 0}, {n - 7, 0}, {0, n - 7}} {
		ox, oy := orig[0], orig[1]
		if !urlQR.Modules[oy][ox] || !urlQR.Modules[oy+3][ox+3] || urlQR.Modules[oy+1][ox+1] {
			t.Fatalf("invalid finder pattern at (%d,%d)", ox, oy)
		}
	}

	// Verify timing strips alternate
	for i := 8; i < n-8; i++ {
		want := i%2 == 0
		if urlQR.Modules[6][i] != want || urlQR.Modules[i][6] != want {
			t.Fatalf("timing pattern mismatch at index %d", i)
		}
	}

	// Long Yggdrasil invite link (version <= 10)
	invite := "questcall://pair/" + strings.Repeat("ab", 32) + "@tcp://192.168.1.42:49200"
	invQR, err := EncodeQR(invite)
	if err != nil {
		t.Fatalf("EncodeQR invite: %v", err)
	}
	if invQR.Size <= 21 {
		t.Fatalf("expected multi-version QR for long link, got size=%d", invQR.Size)
	}

	// Render onto RGBA canvas and confirm black & white contrast pixels exist
	mod := 4
	w := urlQR.RenderPixelWidth(mod)
	canvas := image.NewRGBA(image.Rect(0, 0, w+20, w+20))
	RenderQR(canvas, urlQR, 10, 10, mod)

	darkCount, lightCount := 0, 0
	for py := 10; py < 10+w; py += mod {
		for px := 10; px < 10+w; px += mod {
			c := canvas.RGBAAt(px, py)
			if c.R < 30 && c.G < 30 {
				darkCount++
			} else if c.R > 240 && c.G > 240 {
				lightCount++
			}
		}
	}
	if darkCount < 50 || lightCount < 50 {
		t.Fatalf("expected high-contrast QR modules, got dark=%d light=%d", darkCount, lightCount)
	}
}
