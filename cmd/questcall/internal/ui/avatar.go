package ui

import (
	"hash/fnv"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"strings"
	"unicode/utf8"
)

var avatarPalettes = [][2]color.RGBA{
	{{0x1E, 0x3A, 0x8A, 0xFF}, {0x38, 0xBD, 0xF8, 0xFF}},
	{{0x7C, 0x2D, 0x12, 0xFF}, {0xFB, 0x92, 0x3C, 0xFF}},
	{{0x06, 0x4E, 0x3B, 0xFF}, {0x34, 0xD3, 0x99, 0xFF}},
	{{0x58, 0x1C, 0x87, 0xFF}, {0xE8, 0x79, 0xF9, 0xFF}},
	{{0x88, 0x13, 0x37, 0xFF}, {0xFB, 0x71, 0x85, 0xFF}},
	{{0x13, 0x4E, 0x4A, 0xFF}, {0x2D, 0xD4, 0xBF, 0xFF}},
}

// PresetAvatars returns the built-in 16-bit pixel avatar IDs selectable in Admin Setup.
func PresetAvatars() []string {
	return []string{"fox", "cat", "robot", "knight", "astronaut", "dragon"}
}

var presetSprites = map[string][8]string{
	"fox": {
		".O....O.",
		"OO....OO",
		"OOOOOOOO",
		"OOKOOOKO",
		"OOOOOOOO",
		".OOWWOO.",
		"..OKKO..",
		"...OO...",
	},
	"cat": {
		".P....P.",
		"PP....PP",
		"PPPPPPPP",
		"PPYPPPYP",
		"PPPPPPPP",
		".PPKKPP.",
		"..PPPP..",
		"........",
	},
	"robot": {
		"...CC...",
		"..CCCC..",
		".CCCCCC.",
		".CKCCKC.",
		".CCCCCC.",
		".CKKKKC.",
		"..CCCC..",
		"........",
	},
	"knight": {
		"..SSSS..",
		".SSSSSS.",
		".SKKKKS.",
		".SYSSYS.",
		".SSSSSS.",
		"..SSSS..",
		"..RRRR..",
		"........",
	},
	"astronaut": {
		"..WWWW..",
		".WWWWWW.",
		".WCCCCW.",
		".WCCCCW.",
		".WWWWWW.",
		"..WWWW..",
		"..WWWW..",
		"........",
	},
	"dragon": {
		".G....G.",
		".GGGGGG.",
		"GGRGGRGG",
		"GGGGGGGG",
		"GGYYYYGG",
		".GGGGGG.",
		"..GGGG..",
		"........",
	},
	"group": {
		".C....C.",
		"CC.YY.CC",
		"C.YYYY.C",
		"..YKKY..",
		".CCYYCC.",
		"CCCCCCCC",
		".CC..CC.",
		"........",
	},
}

var spriteColors = map[byte]color.RGBA{
	'O': {0xF9, 0x73, 0x16, 0xFF},
	'W': {0xF8, 0xFA, 0xFC, 0xFF},
	'K': {0x0F, 0x17, 0x2A, 0xFF},
	'P': {0xE8, 0x79, 0xF9, 0xFF},
	'Y': {0xFA, 0xCC, 0x15, 0xFF},
	'C': {0x38, 0xBD, 0xF8, 0xFF},
	'S': {0xCB, 0xD5, 0xE1, 0xFF},
	'R': {0xEF, 0x44, 0x44, 0xFF},
	'G': {0x22, 0xC5, 0x5E, 0xFF},
}

// LoadOrGenerateAvatar loads an image from avatarPath (or preset sprite "preset:<id>"),
// scales/crops it to size x size, or synthesizes a retro monogram avatar if missing.
func LoadOrGenerateAvatar(name, avatarPath string, size int) *image.RGBA {
	if strings.HasPrefix(avatarPath, "preset:") {
		id := strings.TrimPrefix(avatarPath, "preset:")
		if _, ok := presetSprites[id]; ok {
			return renderPresetAvatar(id, size)
		}
	}
	if _, ok := presetSprites[avatarPath]; ok {
		return renderPresetAvatar(avatarPath, size)
	}
	if avatarPath != "" {
		if f, err := os.Open(avatarPath); err == nil {
			defer f.Close()
			if src, _, err := image.Decode(f); err == nil {
				return cropScaleCircular(src, size)
			}
		}
	}
	return generateFallbackAvatar(name, size)
}

func renderPresetAvatar(id string, size int) *image.RGBA {
	spr := presetSprites[id]
	dst := drawCircularBackdrop(id, size)
	pxSize := size / 12
	if pxSize < 3 {
		pxSize = 3
	}
	x0 := (size - 8*pxSize) / 2
	y0 := (size - 8*pxSize) / 2
	for row := 0; row < 8; row++ {
		for col := 0; col < 8; col++ {
			ch := spr[row][col]
			if colDef, ok := spriteColors[ch]; ok {
				fillRectOpaque(dst, x0+col*pxSize, y0+row*pxSize, pxSize, pxSize, colDef)
			}
		}
	}
	return dst
}

func cropScaleCircular(src image.Image, size int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	side := sw
	if sh < side {
		side = sh
	}
	offX := b.Min.X + (sw-side)/2
	offY := b.Min.Y + (sh-side)/2

	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	radius := float64(size) / 2.0
	cx, cy := radius-0.5, radius-0.5

	for y := 0; y < size; y++ {
		sy := offY + (y*side)/size
		for x := 0; x < size; x++ {
			dx := float64(x) - cx
			dy := float64(y) - cy
			dist := math.Hypot(dx, dy)
			if dist > radius {
				continue
			}
			sx := offX + (x*side)/size
			r, g, bl, _ := src.At(sx, sy).RGBA()
			alpha := uint8(255)
			if dist > radius-1.5 {
				t := (radius - dist) / 1.5
				if t < 0 {
					t = 0
				}
				alpha = uint8(t * 255)
			}
			dst.SetRGBA(x, y, color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8), alpha})
		}
	}
	return dst
}

func drawCircularBackdrop(seed string, size int) *image.RGBA {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(seed)))
	pal := avatarPalettes[int(h.Sum32())%len(avatarPalettes)]

	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	radius := float64(size) / 2.0
	cx, cy := radius-0.5, radius-0.5

	for y := 0; y < size; y++ {
		t := float64(y) / float64(size)
		bg := lerpColor(pal[0], pal[1], t*0.55)
		for x := 0; x < size; x++ {
			dist := math.Hypot(float64(x)-cx, float64(y)-cy)
			if dist > radius {
				continue
			}
			col := bg
			if ((x/8)+(y/8))%2 == 0 {
				col = lerpColor(bg, pal[1], 0.08)
			}
			if dist > radius-1.5 {
				edge := (radius - dist) / 1.5
				if edge < 0 {
					edge = 0
				}
				col.A = uint8(edge * 255)
			}
			dst.SetRGBA(x, y, col)
		}
	}
	return dst
}

func generateFallbackAvatar(name string, size int) *image.RGBA {
	dst := drawCircularBackdrop(name, size)
	initial := "?"
	if r, _ := utf8.DecodeRuneInString(strings.TrimSpace(name)); r != utf8.RuneError && r != 0 {
		initial = strings.ToUpper(string(r))
	}
	scale := size / 14
	if scale < 3 {
		scale = 3
	}
	tw, th := MeasureText(scale, initial)
	DrawText(dst, (size-tw)/2, (size-th)/2, scale, color.RGBA{0xF8, 0xFA, 0xFC, 0xFF}, initial)
	return dst
}
