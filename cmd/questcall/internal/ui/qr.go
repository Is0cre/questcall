package ui

import (
	"fmt"
	"image"
	"image/color"
)

// QRCode holds a binary QR matrix (true = dark module, false = light module).
type QRCode struct {
	Version int
	Size    int
	Modules [][]bool
}

type qrVersionSpec struct {
	version    int
	totalBytes int
	dataBytes  int
	ecBytes    int
	alignment  []int
}

// Byte-mode Level-L QR specs for Versions 1..10 (up to 271 bytes).
var qrSpecsL = []qrVersionSpec{
	{1, 26, 19, 7, nil},
	{2, 44, 34, 10, []int{6, 18}},
	{3, 70, 55, 15, []int{6, 22}},
	{4, 100, 80, 20, []int{6, 26}},
	{5, 134, 108, 26, []int{6, 30}},
	{6, 172, 136, 36, []int{6, 34}},
	{7, 196, 156, 40, []int{6, 22, 38}},
	{8, 242, 194, 48, []int{6, 24, 42}},
	{9, 292, 232, 60, []int{6, 26, 46}},
	{10, 346, 274, 72, []int{6, 28, 50}},
}

// GF(256) tables with primitive polynomial 0x11d (x^8 + x^4 + x^3 + x^2 + 1).
var (
	gfExp [512]byte
	gfLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func rsGeneratorPoly(degree int) []byte {
	poly := []byte{1}
	for i := 0; i < degree; i++ {
		next := make([]byte, len(poly)+1)
		factor := gfExp[i]
		for j, coef := range poly {
			next[j] ^= coef
			next[j+1] ^= gfMul(coef, factor)
		}
		poly = next
	}
	return poly
}

func rsComputeECC(data []byte, ecLen int) []byte {
	gen := rsGeneratorPoly(ecLen)
	buf := make([]byte, len(data)+ecLen)
	copy(buf, data)
	for i := 0; i < len(data); i++ {
		coef := buf[i]
		if coef == 0 {
			continue
		}
		for j := 0; j < len(gen); j++ {
			buf[i+j] ^= gfMul(gen[j], coef)
		}
	}
	return buf[len(data):]
}

// Block interleaving counts for Level-L versions 1..10 per ISO 18004 Table 9.
func qrBlockStructureL(version int) (g1Blocks, g1Data, g2Blocks, g2Data, ecPerBlock int) {
	switch version {
	case 1:
		return 1, 19, 0, 0, 7
	case 2:
		return 1, 34, 0, 0, 10
	case 3:
		return 1, 55, 0, 0, 15
	case 4:
		return 1, 80, 0, 0, 20
	case 5:
		return 1, 108, 0, 0, 26
	case 6:
		return 2, 68, 0, 0, 18
	case 7:
		return 2, 78, 0, 0, 20
	case 8:
		return 2, 97, 0, 0, 24
	case 9:
		return 2, 116, 0, 0, 30
	case 10:
		return 2, 68, 2, 69, 18
	default:
		return 0, 0, 0, 0, 0
	}
}

// EncodeQR encodes text into an ISO/IEC 18004 Level-L QR code matrix.
func EncodeQR(text string) (*QRCode, error) {
	raw := []byte(text)
	var spec *qrVersionSpec
	for i := range qrSpecsL {
		s := &qrSpecsL[i]
		countBits := 8
		if s.version >= 10 {
			countBits = 16
		}
		capBytes := (s.dataBytes*8 - 4 - countBits) / 8
		if len(raw) <= capBytes {
			spec = s
			break
		}
	}
	if spec == nil {
		return nil, fmt.Errorf("qr payload too long (%d bytes)", len(raw))
	}

	bits := make([]byte, 0, spec.dataBytes*8)
	appendBits := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>i)&1))
		}
	}

	// Byte mode (0100) + char count + bytes
	appendBits(0b0100, 4)
	if spec.version >= 10 {
		appendBits(len(raw), 16)
	} else {
		appendBits(len(raw), 8)
	}
	for _, b := range raw {
		appendBits(int(b), 8)
	}
	// Terminator (up to 4 zeros)
	rem := spec.dataBytes*8 - len(bits)
	if rem > 4 {
		rem = 4
	}
	appendBits(0, rem)
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}

	dataWords := make([]byte, 0, spec.dataBytes)
	for i := 0; i < len(bits); i += 8 {
		var w byte
		for j := 0; j < 8; j++ {
			w = (w << 1) | bits[i+j]
		}
		dataWords = append(dataWords, w)
	}
	padBytes := [2]byte{0xEC, 0x11}
	for p := 0; len(dataWords) < spec.dataBytes; p++ {
		dataWords = append(dataWords, padBytes[p%2])
	}

	codewords := buildInterleavedCodewords(spec.version, dataWords)
	size := spec.version*4 + 17

	// Build function pattern mask + base modules
	isFunc := make([][]bool, size)
	base := make([][]bool, size)
	for y := 0; y < size; y++ {
		isFunc[y] = make([]bool, size)
		base[y] = make([]bool, size)
	}

	placeFinder(base, isFunc, 0, 0)
	placeFinder(base, isFunc, size-7, 0)
	placeFinder(base, isFunc, 0, size-7)
	placeTiming(base, isFunc, size)
	for _, ay := range spec.alignment {
		for _, ax := range spec.alignment {
			if (ax == 6 && ay == 6) || (ax == 6 && ay == size-7) || (ax == size-7 && ay == 6) {
				continue
			}
			placeAlignment(base, isFunc, ax, ay)
		}
	}
	// Dark module + reserve format info strips + version info (V7+)
	base[4*spec.version+9][8] = true
	isFunc[4*spec.version+9][8] = true
	reserveFormat(isFunc, size)
	if spec.version >= 7 {
		placeVersionInfo(base, isFunc, spec.version, size)
	}

	bitStream := make([]bool, 0, len(codewords)*8)
	for _, cw := range codewords {
		for b := 7; b >= 0; b-- {
			bitStream = append(bitStream, ((cw>>b)&1) == 1)
		}
	}

	var bestMat [][]bool
	bestScore := int(^uint(0) >> 1)
	for mask := 0; mask < 8; mask++ {
		mat := cloneMatrix(base)
		placeDataBits(mat, isFunc, bitStream, mask)
		applyFormatBits(mat, size, mask) // Level L (01)
		score := penaltyScore(mat)
		if score < bestScore {
			bestScore = score
			bestMat = mat
		}
	}

	return &QRCode{
		Version: spec.version,
		Size:    size,
		Modules: bestMat,
	}, nil
}

func buildInterleavedCodewords(version int, data []byte) []byte {
	g1B, g1D, g2B, g2D, ecLen := qrBlockStructureL(version)
	totalBlocks := g1B + g2B
	blocks := make([][]byte, totalBlocks)
	ecs := make([][]byte, totalBlocks)
	off := 0
	for i := 0; i < totalBlocks; i++ {
		dLen := g1D
		if i >= g1B {
			dLen = g2D
		}
		blk := append([]byte(nil), data[off:off+dLen]...)
		off += dLen
		blocks[i] = blk
		ecs[i] = rsComputeECC(blk, ecLen)
	}

	maxData := g1D
	if g2D > maxData {
		maxData = g2D
	}
	out := make([]byte, 0, len(data)+totalBlocks*ecLen)
	for col := 0; col < maxData; col++ {
		for b := 0; b < totalBlocks; b++ {
			if col < len(blocks[b]) {
				out = append(out, blocks[b][col])
			}
		}
	}
	for col := 0; col < ecLen; col++ {
		for b := 0; b < totalBlocks; b++ {
			out = append(out, ecs[b][col])
		}
	}
	return out
}

func placeFinder(mat, isFunc [][]bool, x0, y0 int) {
	size := len(mat)
	for dy := -1; dy <= 7; dy++ {
		for dx := -1; dx <= 7; dx++ {
			x, y := x0+dx, y0+dy
			if x < 0 || y < 0 || x >= size || y >= size {
				continue
			}
			isFunc[y][x] = true
			if dx >= 0 && dx <= 6 && dy >= 0 && dy <= 6 {
				dark := dx == 0 || dx == 6 || dy == 0 || dy == 6 || (dx >= 2 && dx <= 4 && dy >= 2 && dy <= 4)
				mat[y][x] = dark
			}
		}
	}
}

func placeTiming(mat, isFunc [][]bool, size int) {
	for i := 8; i < size-8; i++ {
		dark := i%2 == 0
		mat[6][i] = dark
		isFunc[6][i] = true
		mat[i][6] = dark
		isFunc[i][6] = true
	}
}

func placeAlignment(mat, isFunc [][]bool, cx, cy int) {
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			x, y := cx+dx, cy+dy
			isFunc[y][x] = true
			dark := dx == -2 || dx == 2 || dy == -2 || dy == 2 || (dx == 0 && dy == 0)
			mat[y][x] = dark
		}
	}
}

func reserveFormat(isFunc [][]bool, size int) {
	for i := 0; i < 9; i++ {
		if i < size {
			isFunc[8][i] = true
			isFunc[i][8] = true
		}
	}
	for i := 0; i < 8; i++ {
		isFunc[8][size-1-i] = true
		isFunc[size-1-i][8] = true
	}
}

func placeVersionInfo(mat, isFunc [][]bool, version, size int) {
	// BCH(18, 6) with generator 0x1f25
	rem := version << 12
	for i := 17; i >= 12; i-- {
		if (rem & (1 << i)) != 0 {
			rem ^= 0x1f25 << (i - 12)
		}
	}
	bits := (version << 12) | rem
	for i := 0; i < 18; i++ {
		dark := ((bits >> i) & 1) == 1
		r := i / 3
		c := size - 11 + (i % 3)
		mat[r][c] = dark
		isFunc[r][c] = true
		mat[c][r] = dark
		isFunc[c][r] = true
	}
}

func placeDataBits(mat, isFunc [][]bool, bits []bool, mask int) {
	size := len(mat)
	idx := 0
	upward := true
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for step := 0; step < size; step++ {
			y := size - 1 - step
			if !upward {
				y = step
			}
			for dx := 0; dx < 2; dx++ {
				x := right - dx
				if isFunc[y][x] {
					continue
				}
				var bit bool
				if idx < len(bits) {
					bit = bits[idx]
					idx++
				}
				if maskBit(mask, y, x) {
					bit = !bit
				}
				mat[y][x] = bit
			}
		}
		upward = !upward
	}
}

func maskBit(mask, r, c int) bool {
	switch mask {
	case 0:
		return (r+c)%2 == 0
	case 1:
		return r%2 == 0
	case 2:
		return c%3 == 0
	case 3:
		return (r+c)%3 == 0
	case 4:
		return (r/2+c/3)%2 == 0
	case 5:
		return (r*c)%2+(r*c)%3 == 0
	case 6:
		return ((r*c)%2+(r*c)%3)%2 == 0
	case 7:
		return ((r+c)%2+(r*c)%3)%2 == 0
	default:
		return false
	}
}

func applyFormatBits(mat [][]bool, size, mask int) {
	// EC Level L = 0b01
	data := (0b01 << 3) | mask
	rem := data << 10
	for i := 14; i >= 10; i-- {
		if (rem & (1 << i)) != 0 {
			rem ^= 0x537 << (i - 10)
		}
	}
	fmtBits := ((data << 10) | rem) ^ 0x5412

	for i := 0; i < 15; i++ {
		dark := ((fmtBits >> i) & 1) == 1
		// Top-left around finder
		switch {
		case i < 6:
			mat[i][8] = dark
		case i < 8:
			mat[i+1][8] = dark
		default:
			mat[8][14-i] = dark
		}
		// Other edges
		if i < 8 {
			mat[8][size-1-i] = dark
		} else {
			mat[size-15+i][8] = dark
		}
	}
}

func cloneMatrix(src [][]bool) [][]bool {
	out := make([][]bool, len(src))
	for i := range src {
		out[i] = append([]bool(nil), src[i]...)
	}
	return out
}

func penaltyScore(mat [][]bool) int {
	n := len(mat)
	score := 0

	// Rule 1: horizontal & vertical runs >= 5
	for y := 0; y < n; y++ {
		runH, runV := 1, 1
		for x := 1; x < n; x++ {
			if mat[y][x] == mat[y][x-1] {
				runH++
				if runH == 5 {
					score += 3
				} else if runH > 5 {
					score++
				}
			} else {
				runH = 1
			}
			if mat[x][y] == mat[x-1][y] {
				runV++
				if runV == 5 {
					score += 3
				} else if runV > 5 {
					score++
				}
			} else {
				runV = 1
			}
		}
	}

	// Rule 2: 2x2 blocks
	for y := 0; y < n-1; y++ {
		for x := 0; x < n-1; x++ {
			v := mat[y][x]
			if mat[y][x+1] == v && mat[y+1][x] == v && mat[y+1][x+1] == v {
				score += 3
			}
		}
	}

	// Rule 4: dark ratio
	dark := 0
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if mat[y][x] {
				dark++
			}
		}
	}
	pct := (dark * 100) / (n * n)
	diff := pct - 50
	if diff < 0 {
		diff = -diff
	}
	score += (diff / 5) * 10
	return score
}

// RenderPixelWidth returns the total rendered width (including 4-module quiet zone) for modulePx.
func (q *QRCode) RenderPixelWidth(modulePx int) int {
	if q == nil || modulePx <= 0 {
		return 0
	}
	return (q.Size + 4) * modulePx
}

// RenderQR draws a crisp high-contrast QR code with a 2-module white quiet zone onto img.
func RenderQR(img *image.RGBA, qr *QRCode, x, y, modulePx int) {
	if img == nil || qr == nil || modulePx <= 0 {
		return
	}
	quiet := 2
	total := (qr.Size + quiet*2) * modulePx
	white := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	black := color.RGBA{0x09, 0x0E, 0x1A, 0xFF}
	fillRectOpaque(img, x, y, total, total, white)
	for my := 0; my < qr.Size; my++ {
		for mx := 0; mx < qr.Size; mx++ {
			if qr.Modules[my][mx] {
				fillRectOpaque(img, x+(mx+quiet)*modulePx, y+(my+quiet)*modulePx, modulePx, modulePx, black)
			}
		}
	}
}
