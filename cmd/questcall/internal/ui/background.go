package ui

import (
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// LoadRandomSplashBackground picks a splash PNG (or JPEG fallback) from splashDir,
// or loads explicitFile if provided, scaling cleanly to 1280x720.
// Falls back to a dark 16-bit starry gradient if no splash file can be loaded.
func LoadRandomSplashBackground(splashDir, explicitFile string) *image.RGBA {
	return LoadRandomSplashBackgroundForSize(splashDir, explicitFile, ScreenWidth, ScreenHeight)
}

// LoadRandomSplashBackgroundForSize loads and cover-scales a splash background to targetW x targetH.
func LoadRandomSplashBackgroundForSize(splashDir, explicitFile string, targetW, targetH int) *image.RGBA {
	if targetW <= 0 || targetH <= 0 {
		targetW, targetH = ScreenWidth, ScreenHeight
	}
	if explicitFile != "" {
		if bg, err := loadAndCoverScale(explicitFile, targetW, targetH); err == nil {
			return bg
		}
	}

	if splashDir != "" {
		candidates := collectSplashCandidates(splashDir)
		if len(candidates) > 0 {
			rng := rand.New(rand.NewSource(time.Now().UnixNano()))
			perm := rng.Perm(len(candidates))
			for _, idx := range perm {
				if bg, err := loadAndCoverScale(candidates[idx], targetW, targetH); err == nil {
					return bg
				}
			}
		}
	}

	return DefaultStarryBackgroundForSize(targetW, targetH)
}

func collectSplashCandidates(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var pngs, jpgs []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		lower := strings.ToLower(name)
		full := filepath.Join(dir, name)
		switch {
		case strings.HasSuffix(lower, ".png"):
			pngs = append(pngs, full)
		case strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg"):
			jpgs = append(jpgs, full)
		}
	}
	sort.Strings(pngs)
	sort.Strings(jpgs)
	if len(pngs) > 0 {
		return pngs
	}
	return jpgs
}

func loadAndCoverScale(path string, targetW, targetH int) (*image.RGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}

	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, targetW, targetH))

	if sw == targetW && sh == targetH {
		for y := 0; y < targetH; y++ {
			for x := 0; x < targetW; x++ {
				r, g, b, _ := src.At(sb.Min.X+x, sb.Min.Y+y).RGBA()
				dst.SetRGBA(x, y, color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 0xFF})
			}
		}
		return dst, nil
	}

	// Cover-crop preserving aspect ratio
	scaleX := float64(targetW) / float64(sw)
	scaleY := float64(targetH) / float64(sh)
	scale := scaleX
	if scaleY > scale {
		scale = scaleY
	}
	cropW := float64(targetW) / scale
	cropH := float64(targetH) / scale
	offX := float64(sb.Min.X) + (float64(sw)-cropW)/2.0
	offY := float64(sb.Min.Y) + (float64(sh)-cropH)/2.0

	for y := 0; y < targetH; y++ {
		sy := offY + (float64(y)+0.5)*cropH/float64(targetH)
		iy := int(sy)
		if iy >= sb.Max.Y {
			iy = sb.Max.Y - 1
		}
		for x := 0; x < targetW; x++ {
			sx := offX + (float64(x)+0.5)*cropW/float64(targetW)
			ix := int(sx)
			if ix >= sb.Max.X {
				ix = sb.Max.X - 1
			}
			r, g, b, _ := src.At(ix, iy).RGBA()
			dst.SetRGBA(x, y, color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 0xFF})
		}
	}
	return dst, nil
}

// DefaultStarryBackground generates a clean dark 16-bit starry gradient canvas at 1280x720.
func DefaultStarryBackground() *image.RGBA {
	return DefaultStarryBackgroundForSize(ScreenWidth, ScreenHeight)
}

// DefaultStarryBackgroundForSize generates a dark 16-bit starry gradient canvas of dimensions w x h.
func DefaultStarryBackgroundForSize(w, h int) *image.RGBA {
	if w <= 0 || h <= 0 {
		w, h = ScreenWidth, ScreenHeight
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	top := color.RGBA{0x09, 0x0E, 0x20, 0xFF}
	bot := color.RGBA{0x15, 0x20, 0x3D, 0xFF}
	for y := 0; y < h; y++ {
		c := lerpColor(top, bot, float64(y)/float64(max(1, h-1)))
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	usableH := max(60, h-h/4)
	for i := 0; i < 90; i++ {
		sx := (i*197 + 41) % w
		sy := (i*131 + 19) % usableH
		col := color.RGBA{0x94, 0xA3, 0xB8, 0xFF}
		if i%4 == 0 {
			col = color.RGBA{0x2D, 0xD4, 0xBF, 0xFF}
		}
		fillRectOpaque(img, sx, sy, 2, 2, col)
	}
	return img
}
