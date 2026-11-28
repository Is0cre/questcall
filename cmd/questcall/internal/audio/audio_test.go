package audio

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"testing"
	"time"
)

func TestWriteWAVHeader16kMono(t *testing.T) {
	var buf bytes.Buffer
	if err := writeWAVHeader(&buf, 32000); err != nil {
		t.Fatalf("writeWAVHeader: %v", err)
	}
	b := buf.Bytes()
	if len(b) != 44 {
		t.Fatalf("header len = %d, want 44", len(b))
	}
	if string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		t.Fatalf("unexpected RIFF/WAVE magic: %q %q", b[0:4], b[8:12])
	}
	if gotRate := binary.LittleEndian.Uint32(b[24:28]); gotRate != 16000 {
		t.Fatalf("sampleRate = %d, want 16000", gotRate)
	}
	if gotCh := binary.LittleEndian.Uint16(b[22:24]); gotCh != 1 {
		t.Fatalf("channels = %d, want 1", gotCh)
	}
}

func TestMockRecorderAndPlayerLifecycle(t *testing.T) {
	dir := t.TempDir()
	rec := NewRecorder("", true)
	if err := rec.Start(dir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	path, durMs, err := rec.Stop()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if durMs < 40 {
		t.Fatalf("durMs = %d, want >= 40", durMs)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty encoded audio at %q, err=%v", path, err)
	}

	pl := NewPlayer("", true)
	doneCh := make(chan struct{}, 1)
	if err := pl.Play(path, 1, func() { doneCh <- struct{}{} }); err != nil {
		t.Fatalf("Play: %v", err)
	}
	if !pl.IsPlaying() {
		t.Fatal("expected IsPlaying=true")
	}
	pl.Stop()
	if pl.IsPlaying() {
		t.Fatal("expected IsPlaying=false after Stop")
	}
}

func synthTonePCM(freqHz, amp float64) []byte {
	pcm := make([]byte, fftSize*2)
	for i := 0; i < fftSize; i++ {
		s := amp * math.Sin(2*math.Pi*freqHz*float64(i)/float64(sampleRate))
		binary.LittleEndian.PutUint16(pcm[i*2:i*2+2], uint16(int16(s*32767.0)))
	}
	return pcm
}

func TestEqualizerSilenceAndSpectralSeparation(t *testing.T) {
	eq := NewEqualizer()

	// 1. Silence stays zero across all 44 bands
	silence := make([]byte, fftSize*2)
	eq.ProcessPCM(silence)
	bands, _ := eq.Snapshot(EqBands)
	for i, v := range bands {
		if v > 0.01 {
			t.Fatalf("silence band[%d] = %v, want < 0.01", i, v)
		}
	}

	// 2. Low-frequency tone (300 Hz) peaks in low bands, not top bands
	lowTone := synthTonePCM(300, 0.5)
	for i := 0; i < 4; i++ {
		eq.ProcessPCM(lowTone)
	}
	lowBands, _ := eq.Snapshot(EqBands)
	if lowBands[9] < 0.4 {
		t.Fatalf("expected strong low-band response for 300Hz, got band[9]=%v", lowBands[9])
	}
	if lowBands[38] > lowBands[9]*0.3 {
		t.Fatalf("expected 300Hz high band (%v) << low band (%v)", lowBands[38], lowBands[9])
	}

	// 3. High-frequency tone (4500 Hz) peaks in upper bands after reset
	eq.Reset()
	highTone := synthTonePCM(4500, 0.5)
	for i := 0; i < 4; i++ {
		eq.ProcessPCM(highTone)
	}
	highBands, _ := eq.Snapshot(EqBands)
	if highBands[37] < 0.4 {
		t.Fatalf("expected strong high-band response for 4500Hz, got band[37]=%v", highBands[37])
	}
	if highBands[4] > highBands[37]*0.3 {
		t.Fatalf("expected 4500Hz low band (%v) << high band (%v)", highBands[4], highBands[37])
	}

	// 4. Multi-harmonic speech burst creates varied non-uniform band heights, then decays in silence
	eq.Reset()
	for i := 12; i <= 20; i++ {
		eq.ProcessPCM(SynthesizeMockSpeechFrame(i))
	}
	speechBands, speechPeaks := eq.Snapshot(EqBands)
	minB, maxB := float32(1.0), float32(0.0)
	for i := 0; i < EqBands; i++ {
		if speechBands[i] < minB {
			minB = speechBands[i]
		}
		if speechBands[i] > maxB {
			maxB = speechBands[i]
		}
		if speechPeaks[i] < speechBands[i] {
			t.Fatalf("peak[%d]=%v < band[%d]=%v", i, speechPeaks[i], i, speechBands[i])
		}
	}
	if maxB-minB < 0.2 {
		t.Fatalf("expected non-uniform multi-band speech spectrum, got min=%v max=%v", minB, maxB)
	}

	// Silence frames decay bands cleanly
	for i := 0; i < 30; i++ {
		eq.ProcessPCM(silence)
	}
	decayed, _ := eq.Snapshot(EqBands)
	for i, v := range decayed {
		if v > 0.02 {
			t.Fatalf("expected band[%d] to decay near zero, got %v", i, v)
		}
	}
}

func TestComputeRMSAndMockRecorderEqualizer(t *testing.T) {
	silence := make([]byte, 1024)
	if lvl := computeRMS(silence); lvl != 0 {
		t.Fatalf("expected silent PCM RMS=0, got %v", lvl)
	}

	loud := make([]byte, 1024)
	for i := 0; i < len(loud)/2; i++ {
		val := int16(12000 * (1 - 2*(i%2)))
		binary.LittleEndian.PutUint16(loud[i*2:i*2+2], uint16(val))
	}
	if lvl := computeRMS(loud); lvl < 0.5 {
		t.Fatalf("expected loud PCM RMS > 0.5, got %v", lvl)
	}

	dir := t.TempDir()
	rec := NewRecorder("", true)
	if err := rec.Start(dir); err != nil {
		t.Fatal(err)
	}
	time.Sleep(350 * time.Millisecond)
	bands, peaks := rec.Equalizer(EqBands)
	_, _, _ = rec.Stop()

	if len(bands) != EqBands || len(peaks) != EqBands {
		t.Fatalf("Equalizer lens = %d/%d, want %d", len(bands), len(peaks), EqBands)
	}
	hasActive := false
	for _, v := range bands {
		if v > 0.15 {
			hasActive = true
			break
		}
	}
	if !hasActive {
		t.Fatal("expected mock recorder equalizer to show active speech bands")
	}
}
