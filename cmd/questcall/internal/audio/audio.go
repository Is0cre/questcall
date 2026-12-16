package audio

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	sampleRate = 16000
	channels   = 1
	bitsPerSmp = 16

	// EnvCaptureDevice optionally overrides the ALSA capture device passed via `arecord -D`.
	EnvCaptureDevice = "ALSA_CAPTURE_DEVICE"

	defaultStartupWait = 250 * time.Millisecond
)

var arecordListLineRe = regexp.MustCompile(`(?m)^\s*card\s+(\d+):\s*[^,\n]+,\s*device\s+(\d+):`)

type captureAttempt struct {
	device string
	source string
}

type firstReadResult struct {
	data []byte
	err  error
}

type stderrCollector struct {
	mu    sync.Mutex
	lines []string
}

func (c *stderrCollector) add(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.lines) < 32 {
		c.lines = append(c.lines, line)
	}
}

func (c *stderrCollector) summary() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, " | ")
}

// ResolveCaptureOverride resolves an explicit capture device override, preferring
// ALSA_CAPTURE_DEVICE over configDevice.
func ResolveCaptureOverride(configDevice string) (string, string) {
	if envDev := strings.TrimSpace(os.Getenv(EnvCaptureDevice)); envDev != "" {
		return envDev, "env:" + EnvCaptureDevice
	}
	if cfgDev := strings.TrimSpace(configDevice); cfgDev != "" {
		return cfgDev, "config"
	}
	return "", ""
}

// ParseArecordList extracts plughw:<card>,<device> candidates from `arecord -l` output.
func ParseArecordList(output string) []string {
	matches := arecordListLineRe.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		dev := fmt.Sprintf("plughw:%s,%s", m[1], m[2])
		if _, ok := seen[dev]; ok {
			continue
		}
		seen[dev] = struct{}{}
		out = append(out, dev)
	}
	return out
}

func buildArecordArgs(device string) []string {
	args := []string{"-q", "-f", "S16_LE", "-r", "16000", "-c", "1", "-t", "raw", "-"}
	if strings.TrimSpace(device) != "" {
		args = append([]string{"-D", strings.TrimSpace(device)}, args...)
	}
	return args
}

func formatCommandLine(bin string, args []string) string {
	if len(args) == 0 {
		return bin
	}
	return bin + " " + strings.Join(args, " ")
}

// Recorder captures microphone PCM via arecord (or simulates capture in mock mode)
// and encodes the finished clip for Telegram sendVoice.
type Recorder struct {
	mu            sync.Mutex
	mock          bool
	captureDevice string
	activeDevice  string
	active        bool
	cmd           *exec.Cmd
	wavPath       string
	wavFile       *os.File
	pcmBytes      uint32
	startedAt     time.Time
	eq            *Equalizer
	doneCh        chan struct{}
	stopCh        chan struct{}
	stderrCol     *stderrCollector

	logMu         sync.Mutex
	logw          io.Writer
	arecordBin    string
	startupWait   time.Duration
	listDevicesFn func(bin string) (stdout string, stderr string, err error)
}

// NewRecorder creates a voice recorder.
func NewRecorder(captureDevice string, mock bool) *Recorder {
	r := &Recorder{
		captureDevice: captureDevice,
		mock:          mock,
		eq:            NewEqualizer(),
		logw:          os.Stderr,
		arecordBin:    "arecord",
		startupWait:   defaultStartupWait,
	}
	r.listDevicesFn = defaultListCaptureDevices
	return r
}

// SetCaptureDevice updates the configured fallback capture device override.
func (r *Recorder) SetCaptureDevice(device string) {
	r.mu.Lock()
	r.captureDevice = strings.TrimSpace(device)
	r.mu.Unlock()
}

// SetLogWriter overrides the destination for capture diagnostic logs (defaults to os.Stderr).
func (r *Recorder) SetLogWriter(w io.Writer) {
	r.logMu.Lock()
	if w == nil {
		w = os.Stderr
	}
	r.logw = w
	r.logMu.Unlock()
}

func (r *Recorder) logf(format string, args ...any) {
	r.logMu.Lock()
	w := r.logw
	r.logMu.Unlock()
	if w != nil {
		_, _ = fmt.Fprintf(w, format, args...)
	}
}

func defaultListCaptureDevices(bin string) (string, string, error) {
	if bin == "" {
		bin = "arecord"
	}
	var outBuf, errBuf bytes.Buffer
	cmd := exec.Command(bin, "-l")
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func (r *Recorder) probeCaptureDevices() []string {
	fn := r.listDevicesFn
	if fn == nil {
		fn = defaultListCaptureDevices
	}
	stdout, stderr, err := fn(r.arecordBin)
	if trimmedErr := strings.TrimSpace(stderr); trimmedErr != "" {
		r.logf("[audio] arecord -l stderr: %s\n", trimmedErr)
	}
	if err != nil {
		r.logf("[audio] arecord -l failed: %v\n", err)
	}
	devs := ParseArecordList(stdout)
	if len(devs) == 0 {
		r.logf("[audio] arecord -l capture devices: none found\n")
		return nil
	}
	r.logf("[audio] arecord -l capture devices: %s\n", strings.Join(devs, ", "))
	return devs
}

// Start begins recording to a staged file inside outDir.
func (r *Recorder) Start(outDir string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.active {
		return fmt.Errorf("recorder already active")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	base := filepath.Join(outDir, fmt.Sprintf("rec-%d", time.Now().UnixNano()))
	wavPath := base + ".wav"
	r.wavPath = wavPath
	r.pcmBytes = 0
	r.activeDevice = ""
	r.stderrCol = nil
	if r.eq == nil {
		r.eq = NewEqualizer()
	}
	r.eq.Reset()
	r.startedAt = time.Now()
	r.doneCh = make(chan struct{})
	r.stopCh = make(chan struct{})

	if r.mock {
		r.activeDevice = "mock"
		r.active = true
		go r.runMockLoop()
		return nil
	}

	if override, src := ResolveCaptureOverride(r.captureDevice); override != "" {
		return r.startCaptureAttempt(wavPath, captureAttempt{device: override, source: src})
	}

	errDefault := r.startCaptureAttempt(wavPath, captureAttempt{device: "", source: "default"})
	if errDefault == nil {
		return nil
	}

	probed := r.probeCaptureDevices()
	if len(probed) == 0 {
		return errDefault
	}

	lastErr := errDefault
	for _, dev := range probed {
		if err := r.startCaptureAttempt(wavPath, captureAttempt{device: dev, source: "arecord -l fallback"}); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return fmt.Errorf("all capture attempts failed (default: %v; last fallback: %w)", errDefault, lastErr)
}

func (r *Recorder) startCaptureAttempt(wavPath string, att captureAttempt) error {
	bin := r.arecordBin
	if bin == "" {
		bin = "arecord"
	}
	waitDur := r.startupWait
	if waitDur <= 0 {
		waitDur = defaultStartupWait
	}
	devLabel := att.device
	if devLabel == "" {
		devLabel = "default"
	}

	args := buildArecordArgs(att.device)
	r.logf("[audio] capture start (device=%s, source=%s): %s\n", devLabel, att.source, formatCommandLine(bin, args))

	f, err := os.OpenFile(wavPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := writeWAVHeader(f, 0); err != nil {
		_ = f.Close()
		_ = os.Remove(wavPath)
		return err
	}

	cmd := exec.Command(bin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = f.Close()
		_ = os.Remove(wavPath)
		return fmt.Errorf("arecord stdout pipe (%s): %w", devLabel, err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = f.Close()
		_ = os.Remove(wavPath)
		return fmt.Errorf("arecord stderr pipe (%s): %w", devLabel, err)
	}

	if err := cmd.Start(); err != nil {
		_ = f.Close()
		_ = os.Remove(wavPath)
		r.logf("[audio] capture start failed (device=%s): %v\n", devLabel, err)
		return fmt.Errorf("start arecord (%s): %w", devLabel, err)
	}

	stderrCol := &stderrCollector{}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		scanner := bufio.NewScanner(stderrPipe)
		scanner.Buffer(make([]byte, 0, 4096), 64*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			stderrCol.add(line)
			r.logf("[audio] arecord stderr (%s): %s\n", devLabel, line)
		}
	}()

	firstCh := make(chan firstReadResult, 1)
	go func() {
		buf := make([]byte, fftSize*2)
		n, rerr := stdout.Read(buf)
		var data []byte
		if n > 0 {
			data = buf[:n]
		}
		firstCh <- firstReadResult{data: data, err: rerr}
	}()

	select {
	case res := <-firstCh:
		if len(res.data) == 0 {
			<-stderrDone
			waitErr := cmd.Wait()
			_ = f.Close()
			_ = os.Remove(wavPath)
			errSummary := stderrCol.summary()
			r.logf("[audio] capture failed (device=%s): exit=%v read=%v stderr=%q\n", devLabel, waitErr, res.err, errSummary)
			if errSummary != "" {
				return fmt.Errorf("arecord (%s): %s", devLabel, errSummary)
			}
			if waitErr != nil {
				return fmt.Errorf("arecord (%s): %w", devLabel, waitErr)
			}
			return fmt.Errorf("arecord (%s) exited without audio", devLabel)
		}
		if _, werr := f.Write(res.data); werr == nil {
			r.pcmBytes += uint32(len(res.data))
		}
		cp := make([]byte, len(res.data))
		copy(cp, res.data)
		r.eq.ProcessPCM(cp)

		r.cmd = cmd
		r.wavFile = f
		r.wavPath = wavPath
		r.activeDevice = devLabel
		r.stderrCol = stderrCol
		r.active = true
		r.doneCh = make(chan struct{})
		go r.captureLoop(stdout, nil, stderrDone)
		return nil

	case <-time.After(waitDur):
		r.cmd = cmd
		r.wavFile = f
		r.wavPath = wavPath
		r.activeDevice = devLabel
		r.stderrCol = stderrCol
		r.active = true
		r.doneCh = make(chan struct{})
		go r.captureLoop(stdout, firstCh, stderrDone)
		return nil
	}
}

func (r *Recorder) runMockLoop() {
	defer close(r.doneCh)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	step := 0
	for {
		select {
		case <-r.stopCh:
			return
		case <-ticker.C:
			pcm := SynthesizeMockSpeechFrame(step)
			step++
			r.eq.ProcessPCM(pcm)
		}
	}
}

func (r *Recorder) captureLoop(stdout io.ReadCloser, pendingFirst <-chan firstReadResult, stderrDone <-chan struct{}) {
	analyzeCh := make(chan []byte, 8)
	var analyzeWG sync.WaitGroup
	analyzeWG.Add(1)
	go func() {
		defer analyzeWG.Done()
		for frame := range analyzeCh {
			r.eq.ProcessPCM(frame)
		}
	}()

	defer func() {
		close(analyzeCh)
		analyzeWG.Wait()
		if stderrDone != nil {
			<-stderrDone
		}
		close(r.doneCh)
	}()

	handleChunk := func(chunk []byte) {
		r.mu.Lock()
		if r.wavFile != nil {
			_, _ = r.wavFile.Write(chunk)
			r.pcmBytes += uint32(len(chunk))
		}
		r.mu.Unlock()

		cp := make([]byte, len(chunk))
		copy(cp, chunk)
		select {
		case analyzeCh <- cp:
		default:
		}
	}

	if pendingFirst != nil {
		res := <-pendingFirst
		if len(res.data) > 0 {
			handleChunk(res.data)
		}
		if res.err != nil {
			return
		}
	}

	buf := make([]byte, fftSize*2) // 256 samples = 16ms @ 16kHz mono S16_LE
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			handleChunk(buf[:n])
		}
		if err != nil {
			break
		}
	}
}

// Stop stops recording, encodes the clip if possible, and returns filePath and durationMs.
func (r *Recorder) Stop() (string, int, error) {
	r.mu.Lock()
	if !r.active {
		r.mu.Unlock()
		return "", 0, fmt.Errorf("recorder not active")
	}
	r.active = false
	cmd := r.cmd
	f := r.wavFile
	wavPath := r.wavPath
	startedAt := r.startedAt
	doneCh := r.doneCh
	stopCh := r.stopCh
	activeDev := r.activeDevice
	stderrCol := r.stderrCol
	r.cmd = nil
	r.wavFile = nil
	r.stderrCol = nil
	r.mu.Unlock()

	if r.mock {
		close(stopCh)
		<-doneCh
		durMs := int(time.Since(startedAt).Milliseconds())
		if durMs < 1 {
			durMs = 1
		}
		if err := writeMockWAV(wavPath, durMs); err != nil {
			return "", 0, err
		}
		finalPath := encodeForVoice(wavPath)
		return finalPath, durMs, nil
	}

	var waitErr error
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGINT)
		select {
		case <-doneCh:
		case <-time.After(600 * time.Millisecond):
			_ = cmd.Process.Kill()
			<-doneCh
		}
		waitErr = cmd.Wait()
	} else {
		<-doneCh
	}

	r.mu.Lock()
	pcmBytes := r.pcmBytes
	r.mu.Unlock()
	r.eq.Reset()

	if f != nil {
		_ = patchWAVHeader(f, pcmBytes)
		_ = f.Close()
	}

	durMs := 0
	if pcmBytes > 0 {
		durMs = int((uint64(pcmBytes) * 1000) / (sampleRate * channels * (bitsPerSmp / 8)))
	}
	errSummary := stderrCol.summary()
	r.logf("[audio] capture stopped (device=%s, bytes=%d, dur=%dms)\n", activeDev, pcmBytes, durMs)

	if pcmBytes == 0 {
		_ = os.Remove(wavPath)
		r.logf("[audio] capture produced 0 PCM bytes (device=%s, waitErr=%v, stderr=%q)\n", activeDev, waitErr, errSummary)
		if errSummary != "" {
			return "", 0, fmt.Errorf("no audio captured from %s: %s", activeDev, errSummary)
		}
		if waitErr != nil {
			return "", 0, fmt.Errorf("no audio captured from %s: %w", activeDev, waitErr)
		}
		return "", 0, fmt.Errorf("no audio captured from %s", activeDev)
	}

	if durMs < 50 {
		_ = os.Remove(wavPath)
		return "", durMs, nil
	}

	finalPath := encodeForVoice(wavPath)
	return finalPath, durMs, nil
}

// Level returns the smoothed microphone input level (0.0..1.0).
func (r *Recorder) Level() float32 {
	if r.eq == nil {
		return 0
	}
	return r.eq.Level()
}

// Waveform returns the current n-band equalizer levels.
func (r *Recorder) Waveform(n int) []float32 {
	bands, _ := r.Equalizer(n)
	return bands
}

// Equalizer returns the current n-band equalizer levels and floating peak holds.
func (r *Recorder) Equalizer(n int) ([]float32, []float32) {
	if r.eq == nil {
		return make([]float32, n), make([]float32, n)
	}
	return r.eq.Snapshot(n)
}

// Elapsed returns how long the current recording has been running.
func (r *Recorder) Elapsed() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active {
		return 0
	}
	return time.Since(r.startedAt)
}

func computeRMS(pcm []byte) float32 {
	if len(pcm) < 2 {
		return 0
	}
	var sum float64
	count := len(pcm) / 2
	for i := 0; i < count; i++ {
		s := int16(binary.LittleEndian.Uint16(pcm[i*2 : i*2+2]))
		norm := float64(s) / 32768.0
		sum += norm * norm
	}
	rms := math.Sqrt(sum / float64(count))
	const noiseFloor = 0.012
	if rms < noiseFloor {
		return 0
	}
	scaled := (rms - noiseFloor) * 3.8
	if scaled > 1.0 {
		scaled = 1.0
	}
	return float32(scaled)
}

// encodeForVoice converts a WAV file to AAC/M4A (mpv, native on ROCKNIX) or OGG/Opus
// (opusenc / ffmpeg), returning the encoded path on success or wavPath as fallback.
func encodeForVoice(wavPath string) string {
	base := strings.TrimSuffix(wavPath, filepath.Ext(wavPath))

	// ROCKNIX ships /usr/bin/mpv with libavcodec AAC encoder + ipod (M4A) muxer.
	if mpv, err := findExecutable("mpv", "/usr/bin/mpv"); err == nil {
		m4aPath := base + ".m4a"
		cmd := exec.Command(mpv, "--no-video", "--really-quiet", "--of=ipod", "--oac=aac", "--o="+m4aPath, wavPath)
		if cmd.Run() == nil {
			if info, statErr := os.Stat(m4aPath); statErr == nil && info.Size() > 0 {
				_ = os.Remove(wavPath)
				return m4aPath
			}
		}
		_ = os.Remove(m4aPath)
	}

	if opusenc, err := findExecutable("opusenc", "/storage/bin/opusenc"); err == nil {
		oggPath := base + ".ogg"
		cmd := exec.Command(opusenc, "--quiet", "--bitrate", "24", "--vbr", "--comp", "10", wavPath, oggPath)
		if cmd.Run() == nil {
			if info, statErr := os.Stat(oggPath); statErr == nil && info.Size() > 0 {
				_ = os.Remove(wavPath)
				return oggPath
			}
		}
		_ = os.Remove(oggPath)
	}

	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		oggPath := base + ".ogg"
		cmd := exec.Command(ffmpeg, "-y", "-loglevel", "error", "-i", wavPath, "-c:a", "libopus", "-b:a", "24k", "-application", "voip", oggPath)
		if cmd.Run() == nil {
			if info, statErr := os.Stat(oggPath); statErr == nil && info.Size() > 0 {
				_ = os.Remove(wavPath)
				return oggPath
			}
		}
		_ = os.Remove(oggPath)
	}

	return wavPath
}

func findExecutable(name string, fallbacks ...string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, fb := range fallbacks {
		if info, err := os.Stat(fb); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return fb, nil
		}
	}
	return "", fmt.Errorf("%s not found", name)
}

func writeWAVHeader(w io.Writer, dataLen uint32) error {
	var hdr [44]byte
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], 36+dataLen)
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(hdr[22:24], channels)
	binary.LittleEndian.PutUint32(hdr[24:28], sampleRate)
	binary.LittleEndian.PutUint32(hdr[28:32], sampleRate*channels*(bitsPerSmp/8))
	binary.LittleEndian.PutUint16(hdr[32:34], channels*(bitsPerSmp/8))
	binary.LittleEndian.PutUint16(hdr[34:36], bitsPerSmp)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], dataLen)
	_, err := w.Write(hdr[:])
	return err
}

func patchWAVHeader(f *os.File, dataLen uint32) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return writeWAVHeader(f, dataLen)
}

func writeMockWAV(path string, durMs int) error {
	if durMs > 5000 {
		durMs = 5000
	}
	numSamples := (sampleRate * durMs) / 1000
	dataLen := uint32(numSamples * 2)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := writeWAVHeader(f, dataLen); err != nil {
		return err
	}
	buf := make([]byte, numSamples*2)
	for i := 0; i < numSamples; i++ {
		s := int16(8000 * math.Sin(2*math.Pi*440*float64(i)/sampleRate))
		binary.LittleEndian.PutUint16(buf[i*2:i*2+2], uint16(s))
	}
	_, err = f.Write(buf)
	return err
}

// Player plays incoming voice clips via mpv, ffplay, pw-play, or aplay.
type Player struct {
	mu             sync.Mutex
	mock           bool
	playbackDevice string
	playing        bool
	cmd            *exec.Cmd
	cancelCh       chan struct{}
	startedAt      time.Time
	expectedDur    time.Duration
	chimeCmd       *exec.Cmd
	chimePath      string
	chimeCount     int
}

// NewPlayer creates an audio player.
func NewPlayer(playbackDevice string, mock bool) *Player {
	return &Player{
		playbackDevice: playbackDevice,
		mock:           mock,
	}
}

// Play starts asynchronous playback of filePath and invokes onDone when playback completes.
func (p *Player) Play(filePath string, expectedDurSec int, onDone func()) error {
	p.Stop()

	p.mu.Lock()
	defer p.mu.Unlock()

	if expectedDurSec <= 0 {
		expectedDurSec = 2
	}
	dur := time.Duration(expectedDurSec) * time.Second
	p.expectedDur = dur
	p.startedAt = time.Now()
	p.cancelCh = make(chan struct{})

	if p.mock {
		p.playing = true
		cancelCh := p.cancelCh
		go func() {
			timer := time.NewTimer(dur)
			defer timer.Stop()
			select {
			case <-cancelCh:
				return
			case <-timer.C:
				p.mu.Lock()
				if p.cancelCh != cancelCh {
					p.mu.Unlock()
					return
				}
				p.playing = false
				p.mu.Unlock()
				if onDone != nil {
					onDone()
				}
			}
		}()
		return nil
	}

	cmd := p.buildCommand(filePath)
	if cmd == nil {
		return fmt.Errorf("no audio player found (mpv/ffplay/pw-play/aplay)")
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start player: %w", err)
	}

	p.cmd = cmd
	p.playing = true
	cancelCh := p.cancelCh

	go func() {
		_ = cmd.Wait()
		p.mu.Lock()
		wasCanceled := false
		select {
		case <-cancelCh:
			wasCanceled = true
		default:
		}
		p.playing = false
		p.cmd = nil
		p.mu.Unlock()
		if !wasCanceled && onDone != nil {
			onDone()
		}
	}()

	return nil
}

func (p *Player) buildCommand(filePath string) *exec.Cmd {
	ext := strings.ToLower(filepath.Ext(filePath))
	if mpv, err := findExecutable("mpv", "/usr/bin/mpv"); err == nil {
		args := []string{"--no-video", "--really-quiet", "--ao=pulse,pipewire,alsa"}
		if p.playbackDevice != "" {
			args = append(args, "--audio-device="+p.playbackDevice)
		}
		args = append(args, filePath)
		return exec.Command(mpv, args...)
	}
	if ffplay, err := exec.LookPath("ffplay"); err == nil {
		return exec.Command(ffplay, "-nodisp", "-autoexit", "-loglevel", "quiet", filePath)
	}
	if pwplay, err := findExecutable("pw-play", "/usr/bin/pw-play"); err == nil {
		return exec.Command(pwplay, filePath)
	}
	if ext == ".wav" {
		if aplay, err := findExecutable("aplay", "/usr/bin/aplay"); err == nil {
			if p.playbackDevice != "" {
				return exec.Command(aplay, "-q", "-D", p.playbackDevice, filePath)
			}
			return exec.Command(aplay, "-q", filePath)
		}
	}
	return nil
}

// Stop halts any active playback immediately.
func (p *Player) Stop() {
	p.mu.Lock()
	playing := p.playing
	p.playing = false
	cmd := p.cmd
	cancelCh := p.cancelCh
	chimeCmd := p.chimeCmd
	p.cmd = nil
	p.cancelCh = nil
	p.chimeCmd = nil
	p.mu.Unlock()

	if playing && cancelCh != nil {
		close(cancelCh)
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if chimeCmd != nil && chimeCmd.Process != nil {
		_ = chimeCmd.Process.Kill()
	}
}

// PlayChime plays a subtle two-tone notification chime when nothing is currently playing.
// It returns true if the chime was triggered or false if skipped/already busy.
func (p *Player) PlayChime() bool {
	p.mu.Lock()
	if p.playing || p.chimeCmd != nil {
		p.mu.Unlock()
		return false
	}
	if p.mock {
		p.chimeCount++
		p.mu.Unlock()
		return true
	}
	chimePath := p.chimePath
	if chimePath == "" {
		chimePath = filepath.Join(os.TempDir(), "questcall-notify-chime.wav")
		p.chimePath = chimePath
	}
	p.mu.Unlock()

	if info, err := os.Stat(chimePath); err != nil || info.Size() <= 44 {
		if err := writeChimeWAV(chimePath); err != nil {
			return false
		}
	}

	cmd := p.buildChimeCommand(chimePath)
	if cmd == nil {
		return false
	}

	p.mu.Lock()
	if p.playing || p.chimeCmd != nil {
		p.mu.Unlock()
		return false
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "[audio] chime start failed: %v\n", err)
		p.mu.Unlock()
		return false
	}
	p.chimeCmd = cmd
	p.chimeCount++
	p.mu.Unlock()

	go func(c *exec.Cmd) {
		_ = c.Wait()
		p.mu.Lock()
		if p.chimeCmd == c {
			p.chimeCmd = nil
		}
		p.mu.Unlock()
	}(cmd)
	return true
}

// ChimeCount returns the number of incoming notification chimes triggered by PlayChime.
func (p *Player) ChimeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.chimeCount
}

func (p *Player) buildChimeCommand(filePath string) *exec.Cmd {
	if p.playbackDevice == "" {
		if pwplay, err := findExecutable("pw-play", "/usr/bin/pw-play"); err == nil {
			return exec.Command(pwplay, filePath)
		}
		if aplay, err := findExecutable("aplay", "/usr/bin/aplay"); err == nil {
			return exec.Command(aplay, "-q", filePath)
		}
	}
	return p.buildCommand(filePath)
}

func writeChimeWAV(path string) error {
	notes := []struct {
		freqHz float64
		durMs  int
	}{
		{freqHz: 1046.50, durMs: 110}, // C6
		{freqHz: 1318.51, durMs: 150}, // E6
	}
	totalSamples := 0
	for _, n := range notes {
		totalSamples += (sampleRate * n.durMs) / 1000
	}
	dataLen := uint32(totalSamples * 2)

	tmpPath := fmt.Sprintf("%s.tmp-%d", path, time.Now().UnixNano())
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := writeWAVHeader(f, dataLen); err != nil {
		return err
	}

	buf := make([]byte, dataLen)
	offset := 0
	const peakAmp = 7200.0 // clear but gentle ~22% full scale
	for _, n := range notes {
		count := (sampleRate * n.durMs) / 1000
		attack := sampleRate / 100 // 10ms fade-in
		if attack < 1 {
			attack = 1
		}
		for i := 0; i < count; i++ {
			env := 1.0
			if i < attack {
				env = float64(i) / float64(attack)
			} else {
				rem := float64(i-attack) / float64(count-attack)
				env = math.Pow(1.0-rem, 1.8)
			}
			s := int16(peakAmp * env * math.Sin(2*math.Pi*n.freqHz*float64(i)/sampleRate))
			binary.LittleEndian.PutUint16(buf[offset*2:offset*2+2], uint16(s))
			offset++
		}
	}
	if _, err := f.Write(buf); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	cleanup = false
	return os.Rename(tmpPath, path)
}

// IsPlaying reports whether audio playback is currently running.
func (p *Player) IsPlaying() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.playing
}

// Progress returns playback progress in [0.0, 1.0].
func (p *Player) Progress() float32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.playing || p.expectedDur <= 0 {
		return 0
	}
	prog := float32(time.Since(p.startedAt)) / float32(p.expectedDur)
	if prog > 1 {
		prog = 1
	}
	return prog
}
