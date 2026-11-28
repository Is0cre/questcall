package audio

import (
	"encoding/binary"
	"math"
	"math/bits"
	"sync"
)

const (
	fftSize = 256
	EqBands = 44
)

type bandWeight struct {
	bin    int
	weight float64
}

// Equalizer computes a 44-band real-time FFT spectrum with fast attack,
// smooth release decay, and floating peak-hold caps from 16 kHz S16_LE PCM.
type Equalizer struct {
	mu          sync.Mutex
	window      [fftSize]float64
	filters     [EqBands][]bandWeight
	bands       [EqBands]float32
	peaks       [EqBands]float32
	level       float32
	prevSample  float64
	re          [fftSize]float64
	im          [fftSize]float64
}

// NewEqualizer constructs an Equalizer precomputed for 16 kHz mono PCM.
func NewEqualizer() *Equalizer {
	eq := &Equalizer{}
	for i := 0; i < fftSize; i++ {
		eq.window[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(fftSize-1)))
	}

	binHz := float64(sampleRate) / float64(fftSize) // 62.5 Hz per bin
	const fMin = 125.0
	const fMax = 7600.0
	centers := make([]float64, EqBands)
	for b := 0; b < EqBands; b++ {
		t := float64(b) / float64(EqBands-1)
		centers[b] = fMin * math.Pow(fMax/fMin, t)
	}

	for b := 0; b < EqBands; b++ {
		cBin := centers[b] / binHz
		leftBin := cBin - 1.25
		rightBin := cBin + 1.25
		if b > 0 {
			if d := (centers[b] - centers[b-1]) / binHz; d > 1.25 {
				leftBin = cBin - d
			}
		}
		if b < EqBands-1 {
			if d := (centers[b+1] - centers[b]) / binHz; d > 1.25 {
				rightBin = cBin + d
			}
		}

		var weights []bandWeight
		var sumW float64
		for k := 1; k < fftSize/2; k++ {
			kf := float64(k)
			var w float64
			if kf >= leftBin && kf <= cBin {
				w = (kf - leftBin) / (cBin - leftBin)
			} else if kf > cBin && kf <= rightBin {
				w = (rightBin - kf) / (rightBin - cBin)
			}
			if w > 0.01 {
				weights = append(weights, bandWeight{bin: k, weight: w})
				sumW += w
			}
		}
		if len(weights) == 0 {
			k := int(math.Round(cBin))
			if k < 1 {
				k = 1
			}
			if k >= fftSize/2 {
				k = fftSize/2 - 1
			}
			weights = []bandWeight{{bin: k, weight: 1.0}}
			sumW = 1.0
		}
		for i := range weights {
			weights[i].weight /= sumW
		}
		eq.filters[b] = weights
	}
	return eq
}

// Reset clears all band energies, peak holds, and overall level.
func (eq *Equalizer) Reset() {
	eq.mu.Lock()
	defer eq.mu.Unlock()
	clear(eq.bands[:])
	clear(eq.peaks[:])
	eq.level = 0
	eq.prevSample = 0
}

// ProcessPCM analyzes a 16 kHz S16_LE mono PCM frame and updates all 44 equalizer bands.
func (eq *Equalizer) ProcessPCM(pcm []byte) {
	nSamples := len(pcm) / 2
	if nSamples <= 0 {
		return
	}
	if nSamples > fftSize {
		pcm = pcm[len(pcm)-fftSize*2:]
		nSamples = fftSize
	}

	eq.mu.Lock()
	defer eq.mu.Unlock()

	var sumSq float64
	var diffSq float64
	clear(eq.re[:])
	clear(eq.im[:])

	prev := eq.prevSample
	for i := 0; i < nSamples; i++ {
		s := float64(int16(binary.LittleEndian.Uint16(pcm[i*2:i*2+2]))) / 32768.0
		sumSq += s * s
		d := s - prev
		diffSq += d * d
		prev = s
		eq.re[i] = s * eq.window[i]
	}
	eq.prevSample = prev

	rms := math.Sqrt(sumSq / float64(nSamples))
	transient := math.Sqrt(diffSq / float64(nSamples))

	const silenceGate = 0.012
	var target [EqBands]float32
	var newLevel float32

	if rms >= silenceGate {
		scaled := (rms - silenceGate) * 3.8
		if scaled > 1.0 {
			scaled = 1.0
		}
		newLevel = float32(scaled)

		fftInPlace(eq.re[:], eq.im[:])

		normFactor := float64(fftSize) * 0.25
		hfBoost := math.Min(0.25, transient*0.9)

		for b := 0; b < EqBands; b++ {
			var magSum float64
			for _, bw := range eq.filters[b] {
				m := math.Hypot(eq.re[bw.bin], eq.im[bw.bin]) / normFactor
				magSum += m * bw.weight
			}
			// Perceptual high-frequency vocal clarity tilt + consonant transient sensitivity
			tilt := 1.0 + 0.55*(float64(b)/float64(EqBands-1))
			energy := magSum*tilt + hfBoost*(float64(b)/float64(EqBands-1))*0.35
			compressed := math.Log1p(energy*22.0) / math.Log1p(22.0)
			if compressed > 1.0 {
				compressed = 1.0
			}
			if compressed < 0.015 {
				compressed = 0
			}
			target[b] = float32(compressed)
		}
	}

	// Fast attack, smooth ~150ms release decay
	eq.level = eq.level*0.35 + newLevel*0.65
	for b := 0; b < EqBands; b++ {
		if target[b] >= eq.bands[b] {
			eq.bands[b] = eq.bands[b]*0.25 + target[b]*0.75
		} else {
			decayed := eq.bands[b]*0.82 + target[b]*0.18
			if decayed < 0.015 {
				decayed = 0
			}
			eq.bands[b] = decayed
		}

		if eq.bands[b] >= eq.peaks[b] {
			eq.peaks[b] = eq.bands[b]
		} else {
			eq.peaks[b] -= 0.018
			if eq.peaks[b] < eq.bands[b] {
				eq.peaks[b] = eq.bands[b]
			}
		}
	}
}

// Level returns the smoothed overall input level in [0, 1].
func (eq *Equalizer) Level() float32 {
	eq.mu.Lock()
	defer eq.mu.Unlock()
	return eq.level
}

// Snapshot returns copies of the n-band equalizer levels and floating peak holds.
func (eq *Equalizer) Snapshot(n int) ([]float32, []float32) {
	if n <= 0 {
		return nil, nil
	}
	bandsOut := make([]float32, n)
	peaksOut := make([]float32, n)

	eq.mu.Lock()
	defer eq.mu.Unlock()
	limit := n
	if limit > EqBands {
		limit = EqBands
	}
	copy(bandsOut[:limit], eq.bands[:limit])
	copy(peaksOut[:limit], eq.peaks[:limit])
	return bandsOut, peaksOut
}

// SynthesizeMockSpeechFrame produces a 256-sample 16 kHz S16_LE PCM frame alternating
// quiet pauses with multi-harmonic syllabic speech and consonant energy.
func SynthesizeMockSpeechFrame(step int) []byte {
	pcm := make([]byte, fftSize*2)
	cycle := step % 46
	if cycle < 11 || (cycle >= 25 && cycle < 30) {
		return pcm // silence gap
	}

	tBase := float64(step*fftSize) / float64(sampleRate)
	f0 := 155.0 + 45.0*math.Sin(float64(step)*0.23)
	formant1 := 620.0 + 260.0*math.Sin(float64(step)*0.31)
	formant2 := 1750.0 + 650.0*math.Cos(float64(step)*0.19)
	syllableEnv := 0.45 + 0.55*math.Abs(math.Sin(float64(step)*0.48))
	hasFricative := (cycle >= 17 && cycle <= 20) || (cycle >= 38 && cycle <= 41)

	for i := 0; i < fftSize; i++ {
		t := tBase + float64(i)/float64(sampleRate)
		sig := 0.48*math.Sin(2*math.Pi*f0*t) +
			0.28*math.Sin(2*math.Pi*(f0*2.0)*t) +
			0.34*math.Sin(2*math.Pi*formant1*t) +
			0.24*math.Sin(2*math.Pi*formant2*t)
		if hasFricative {
			// High-frequency consonant/sibilant energy (3.8–6.4 kHz)
			sig += 0.32*math.Sin(2*math.Pi*4200.0*t) + 0.24*math.Sin(2*math.Pi*5900.0*t)
		}
		sample := sig * syllableEnv * 0.45
		if sample > 0.95 {
			sample = 0.95
		} else if sample < -0.95 {
			sample = -0.95
		}
		binary.LittleEndian.PutUint16(pcm[i*2:i*2+2], uint16(int16(sample*32767.0)))
	}
	return pcm
}

// fftInPlace computes a radix-2 Cooley-Tukey FFT on len(re) == len(im) == power of 2.
func fftInPlace(re, im []float64) {
	n := len(re)
	shift := 32 - bits.TrailingZeros(uint(n))
	for i := 0; i < n; i++ {
		j := int(bits.Reverse32(uint32(i)) >> shift)
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}

	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		angleStep := -2.0 * math.Pi / float64(size)
		for start := 0; start < n; start += size {
			for k := 0; k < half; k++ {
				angle := angleStep * float64(k)
				wr, wi := math.Cos(angle), math.Sin(angle)
				idx1 := start + k
				idx2 := idx1 + half
				tr := wr*re[idx2] - wi*im[idx2]
				ti := wr*im[idx2] + wi*re[idx2]
				re[idx2] = re[idx1] - tr
				im[idx2] = im[idx1] - ti
				re[idx1] += tr
				im[idx1] += ti
			}
		}
	}
}
