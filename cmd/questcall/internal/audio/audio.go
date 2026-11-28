package audio

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	sampleRate = 16000
	channels   = 1
	bitsPerSmp = 16
)

// Recorder captures microphone PCM via arecord (or simulates capture in mock mode)
// and encodes the finished clip for Telegram sendVoice.
type Recorder struct {
	mu            sync.Mutex
	mock          bool
	captureDevice string
	active        bool
	cmd           *exec.Cmd
	wavPath       string
	wavFile       *os.File
	pcmBytes      uint32
	startedAt     time.Time
	eq            *Equalizer
	doneCh        chan struct{}
	stopCh        chan struct{}
}

// NewRecorder creates a voice recorder.
func NewRecorder(captureDevice string, mock bool) *Recorder {
	return &Recorder{
		captureDevice: captureDevice,
		mock:          mock,
		eq:            NewEqualizer(),
	}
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
	r.wavPath = base + ".wav"
	r.pcmBytes = 0
	if r.eq == nil {
		r.eq = NewEqualizer()
	}
	r.eq.Reset()
	r.startedAt = time.Now()
	r.doneCh = make(chan struct{})
	r.stopCh = make(chan struct{})

	if r.mock {
		r.active = true
		go r.runMockLoop()
		return nil
	}

	args := []string{"-q", "-f", "S16_LE", "-r", "16000", "-c", "1", "-t", "raw", "-"}
	if r.captureDevice != "" {
		args = append([]string{"-D", r.captureDevice}, args...)
	}

	cmd := exec.Command("arecord", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("arecord pipe: %w", err)
	}
	f, err := os.OpenFile(r.wavPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := writeWAVHeader(f, 0); err != nil {
		f.Close()
		os.Remove(r.wavPath)
		return err
	}

	if err := cmd.Start(); err != nil {
		f.Close()
		os.Remove(r.wavPath)
		return fmt.Errorf("start arecord: %w", err)
	}

	r.cmd = cmd
	r.wavFile = f
	r.active = true

	go r.captureLoop(stdout)
	return nil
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

func (r *Recorder) captureLoop(stdout io.ReadCloser) {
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
		close(r.doneCh)
	}()

	buf := make([]byte, fftSize*2) // 256 samples = 16ms @ 16kHz mono S16_LE
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			r.mu.Lock()
			if r.wavFile != nil {
				_, _ = r.wavFile.Write(chunk)
				r.pcmBytes += uint32(n)
			}
			r.mu.Unlock()

			cp := make([]byte, n)
			copy(cp, chunk)
			select {
			case analyzeCh <- cp:
			default:
			}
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
	r.cmd = nil
	r.wavFile = nil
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

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGINT)
		select {
		case <-doneCh:
		case <-time.After(600 * time.Millisecond):
			_ = cmd.Process.Kill()
			<-doneCh
		}
		_ = cmd.Wait()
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

	durMs := int(time.Since(startedAt).Milliseconds())
	if pcmBytes > 0 {
		durMs = int((uint64(pcmBytes) * 1000) / (sampleRate * channels * (bitsPerSmp / 8)))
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
	p.expectedDur = time.Duration(expectedDurSec) * time.Second
	p.startedAt = time.Now()
	p.cancelCh = make(chan struct{})

	if p.mock {
		p.playing = true
		cancelCh := p.cancelCh
		go func() {
			timer := time.NewTimer(p.expectedDur)
			defer timer.Stop()
			select {
			case <-cancelCh:
				return
			case <-timer.C:
				p.mu.Lock()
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
	if !p.playing {
		p.mu.Unlock()
		return
	}
	p.playing = false
	cmd := p.cmd
	cancelCh := p.cancelCh
	p.cmd = nil
	p.cancelCh = nil
	p.mu.Unlock()

	if cancelCh != nil {
		close(cancelCh)
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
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
