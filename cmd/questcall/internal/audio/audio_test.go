package audio

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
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

func TestParseArecordList(t *testing.T) {
	rk3566Output := `**** List of CAPTURE Hardware Devices ****
card 1: rk817ext [rk817_ext], device 0: fe410000.i2s-rk817-hifi rk817-hifi-0 []
  Subdevices: 1/1
  Subdevice #0: subdevice #0
`
	if got := ParseArecordList(rk3566Output); !reflect.DeepEqual(got, []string{"plughw:1,0"}) {
		t.Fatalf("RK3566 ParseArecordList = %v, want [plughw:1,0]", got)
	}

	multiOutput := `card 0: PCH [HDA Intel PCH], device 0: ALC892 Analog [ALC892 Analog]
card 0: PCH [HDA Intel PCH], device 0: duplicate line
card 2: Mic [USB Audio Device], device 1: USB Audio [USB Audio]
`
	if got := ParseArecordList(multiOutput); !reflect.DeepEqual(got, []string{"plughw:0,0", "plughw:2,1"}) {
		t.Fatalf("multi ParseArecordList = %v, want [plughw:0,0 plughw:2,1]", got)
	}

	if got := ParseArecordList("**** List of CAPTURE Hardware Devices ****\n"); len(got) != 0 {
		t.Fatalf("empty ParseArecordList = %v, want empty", got)
	}
}

func TestResolveCaptureOverride(t *testing.T) {
	t.Setenv(EnvCaptureDevice, "")
	if dev, src := ResolveCaptureOverride(""); dev != "" || src != "" {
		t.Fatalf("unset ResolveCaptureOverride = (%q, %q), want empty", dev, src)
	}
	if dev, src := ResolveCaptureOverride("plughw:1,0"); dev != "plughw:1,0" || src != "config" {
		t.Fatalf("config ResolveCaptureOverride = (%q, %q), want (plughw:1,0, config)", dev, src)
	}
	t.Setenv(EnvCaptureDevice, "plughw:2,0")
	if dev, src := ResolveCaptureOverride("plughw:1,0"); dev != "plughw:2,0" || src != "env:ALSA_CAPTURE_DEVICE" {
		t.Fatalf("env ResolveCaptureOverride = (%q, %q), want (plughw:2,0, env:ALSA_CAPTURE_DEVICE)", dev, src)
	}
}

func writeFakeArecordScript(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "arecord")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake arecord: %v", err)
	}
	return p
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRecorderFallbackFromCard0AndDiagnostics(t *testing.T) {
	t.Setenv(EnvCaptureDevice, "")
	fakeBin := writeFakeArecordScript(t, `#!/usr/bin/env bash
if [[ "$1" == "-l" ]]; then
  cat <<'EOF'
**** List of CAPTURE Hardware Devices ****
card 1: rk817ext [rk817_ext], device 0: fe410000.i2s-rk817-hifi rk817-hifi-0 []
  Subdevices: 1/1
EOF
  exit 0
fi

dev=""
for ((i=1; i<=$#; i++)); do
  arg="${!i}"
  if [[ "$arg" == "-D" ]]; then
    j=$((i+1))
    dev="${!j}"
  fi
done

if [[ -z "$dev" ]]; then
  echo "arecord: main:852: audio open error: No such file or directory" >&2
  exit 1
fi

if [[ "$dev" == "plughw:1,0" ]]; then
  echo "arecord diag: using capture hardware $dev" >&2
  trap 'exit 0' INT TERM
  while true; do
    dd if=/dev/zero bs=512 count=1 status=none 2>/dev/null | tr '\000' '\020'
    sleep 0.01
  done
fi

echo "arecord: unexpected device $dev" >&2
exit 1
`)

	var logBuf syncLogBuffer
	rec := NewRecorder("", false)
	rec.arecordBin = fakeBin
	rec.startupWait = 200 * time.Millisecond
	rec.SetLogWriter(&logBuf)

	outDir := t.TempDir()
	if err := rec.Start(outDir); err != nil {
		t.Fatalf("Start with card-0 failure -> plughw:1,0 fallback failed: %v\nlogs:\n%s", err, logBuf.String())
	}
	time.Sleep(120 * time.Millisecond)
	path, durMs, err := rec.Stop()
	if err != nil {
		t.Fatalf("Stop: %v\nlogs:\n%s", err, logBuf.String())
	}
	if durMs < 50 {
		t.Fatalf("durMs = %d, want >= 50", durMs)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty recorded output at %q, err=%v", path, err)
	}

	logs := logBuf.String()
	for _, want := range []string{
		"device=default",
		"audio open error: No such file or directory",
		"arecord -l capture devices: plughw:1,0",
		"device=plughw:1,0",
		"-D plughw:1,0",
		"arecord diag: using capture hardware plughw:1,0",
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("logs missing %q\nfull logs:\n%s", want, logs)
		}
	}
}

func TestRecorderExplicitOverrideNoFallbackAndLogsStderr(t *testing.T) {
	t.Setenv(EnvCaptureDevice, "plughw:2,0")
	fakeBin := writeFakeArecordScript(t, `#!/usr/bin/env bash
if [[ "$1" == "-l" ]]; then
  echo "card 1: rk817ext [rk817_ext], device 0: fe410000.i2s-rk817-hifi rk817-hifi-0 []"
  exit 0
fi
echo "arecord: main:852: audio open error: Permission denied" >&2
exit 1
`)

	var logBuf syncLogBuffer
	rec := NewRecorder("plughw:1,0", false)
	rec.arecordBin = fakeBin
	rec.startupWait = 200 * time.Millisecond
	rec.SetLogWriter(&logBuf)

	err := rec.Start(t.TempDir())
	if err == nil {
		t.Fatal("expected Start error when explicit ALSA_CAPTURE_DEVICE override fails")
	}
	if !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("unexpected error: %v", err)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "source=env:ALSA_CAPTURE_DEVICE") || !strings.Contains(logs, "-D plughw:2,0") {
		t.Fatalf("expected explicit override command in logs:\n%s", logs)
	}
	if strings.Contains(logs, "plughw:1,0") {
		t.Fatalf("did not expect fallback to plughw:1,0 when explicit override is set:\n%s", logs)
	}
}

func TestPlayerPlayChimeNonInterruptingAndWAV(t *testing.T) {
	chimeWAV := filepath.Join(t.TempDir(), "chime.wav")
	if err := writeChimeWAV(chimeWAV); err != nil {
		t.Fatalf("writeChimeWAV: %v", err)
	}
	raw, err := os.ReadFile(chimeWAV)
	if err != nil {
		t.Fatalf("read chime wav: %v", err)
	}
	if len(raw) <= 44 || string(raw[:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		t.Fatalf("invalid chime WAV header/length: %d", len(raw))
	}
	if rate := binary.LittleEndian.Uint32(raw[24:28]); rate != 16000 {
		t.Fatalf("chime sample rate = %d, want 16000", rate)
	}
	var maxSample int
	for i := 44; i+1 < len(raw); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(raw[i : i+2])))
		if v < 0 {
			v = -v
		}
		if v > maxSample {
			maxSample = v
		}
	}
	if maxSample == 0 || maxSample > 8200 {
		t.Fatalf("unexpected chime peak amplitude = %d (want subtle non-zero <= 8200)", maxSample)
	}

	pl := NewPlayer("", true)
	if !pl.PlayChime() {
		t.Fatal("expected PlayChime to succeed when idle")
	}
	if pl.ChimeCount() != 1 {
		t.Fatalf("ChimeCount = %d, want 1", pl.ChimeCount())
	}

	if err := pl.Play("mock.wav", 2, nil); err != nil {
		t.Fatalf("Play: %v", err)
	}
	if pl.PlayChime() {
		t.Fatal("expected PlayChime to return false while active voice playback is running")
	}
	if !pl.IsPlaying() || pl.ChimeCount() != 1 {
		t.Fatalf("PlayChime interrupted playback or incremented count: playing=%v chimes=%d", pl.IsPlaying(), pl.ChimeCount())
	}
	pl.Stop()
}
