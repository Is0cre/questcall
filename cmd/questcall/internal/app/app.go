package app

import (
	"context"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/audio"
	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/display"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
	"github.com/Is0cre/questcall/cmd/questcall/internal/ui"
)

// App coordinates UI rendering, gamepad events, audio capture/playback,
// embedded Yggdrasil P2P mesh, RetroArch Netplay tunnel, and Telegram fallback sync.
type App struct {
	cfg      config.Config
	contacts []config.Contact
	avatars  []*image.RGBA
	bg       *image.RGBA
	allowed  map[int64]bool
	store    *relay.Store
	tg       *relay.Client
	mesh     *mesh.Node
	rec      *audio.Recorder
	player   *audio.Player
	backend  display.Backend
	width    int
	height   int
	mock     bool

	mu             sync.Mutex
	selected       int
	recording      bool
	toast          string
	toastUntil     time.Time
	wifiOnline     bool
	syncing        bool
	tick           int
	mockMsgSeq     int64
	setupMode      bool
	setupURL       string
	setupQR        *ui.QRCode
	mockNetplay    bool
	lastPres       map[string]mesh.Presence
	txTrigger      chan struct{}
	dirtyCh        chan struct{}
	netplayCmdOnce bool
}

// New constructs an App instance with optional Telegram client.
func New(cfg config.Config, contacts []config.Contact, store *relay.Store, tg *relay.Client, backend display.Backend, mock bool) *App {
	w, h := display.BackendScreenSize(backend, ui.ScreenWidth, ui.ScreenHeight)
	a := &App{
		cfg:        cfg,
		store:      store,
		tg:         tg,
		rec:        audio.NewRecorder(cfg.AudioCaptureDevice, mock),
		player:     audio.NewPlayer(cfg.AudioPlaybackDevice, mock),
		backend:    backend,
		width:      w,
		height:     h,
		mock:       mock,
		wifiOnline: mock,
		lastPres:   make(map[string]mesh.Presence),
		txTrigger:  make(chan struct{}, 4),
		dirtyCh:    make(chan struct{}, 16),
	}
	a.bg = ui.LoadRandomSplashBackgroundForSize(cfg.BgDir, cfg.BgFile, w, h)
	a.applyContactsLocked(contacts)
	return a
}

// SetMesh attaches the running Yggdrasil mesh node and wires incoming P2P callbacks.
func (a *App) SetMesh(node *mesh.Node) {
	a.mu.Lock()
	a.mesh = node
	a.mu.Unlock()
	a.refreshSetupQRLocked()
}

// SetSetupMode switches the QR Admin Setup screen on or off.
func (a *App) SetSetupMode(enabled bool) {
	a.mu.Lock()
	a.setupMode = enabled
	a.mu.Unlock()
	a.refreshSetupQRLocked()
	a.markDirty()
}

// UpdateConfig hot-reloads configuration, contacts, and Telegram credentials after websetup edits.
func (a *App) UpdateConfig(cfg config.Config, contacts []config.Contact) {
	a.mu.Lock()
	a.cfg = cfg
	a.applyContactsLocked(contacts)
	if !a.mock && strings.TrimSpace(cfg.BotToken) != "" && cfg.BotToken != "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN" {
		if a.tg == nil || a.tg.Token != cfg.BotToken {
			a.tg = relay.NewClient(cfg.BotToken)
		}
	}
	a.setToastLocked("SETUP SAVED!", 2200*time.Millisecond)
	a.mu.Unlock()
	a.refreshSetupQRLocked()
	a.triggerOutbox()
	a.markDirty()
}

// OnMeshVoice handles an incoming P2P encrypted voice clip delivered via Yggdrasil.
func (a *App) OnMeshVoice(v mesh.IncomingVoice) {
	a.mu.Lock()
	var matched *config.Contact
	for i := range a.contacts {
		if strings.EqualFold(a.contacts[i].PublicKey, v.SenderPubHex) {
			c := a.contacts[i]
			matched = &c
			break
		}
	}
	a.mu.Unlock()

	if matched == nil {
		_ = os.Remove(v.FilePath)
		return
	}
	_ = a.store.AddIncoming(relay.InboxMessage{
		MessageID:   time.Now().UnixNano(),
		ChatID:      matched.QueueKey(),
		PeerKey:     v.SenderPubHex,
		FilePath:    v.FilePath,
		DurationSec: v.DurationSec,
		ReceivedAt:  v.ReceivedAt,
		Unread:      true,
	})
	a.setToast(fmt.Sprintf("VOICE FROM %s", strings.ToUpper(matched.Name)), 2500*time.Millisecond)
	a.markDirty()
}

func (a *App) applyContactsLocked(contacts []config.Contact) {
	a.contacts = append([]config.Contact(nil), contacts...)
	a.avatars = make([]*image.RGBA, len(a.contacts))
	a.allowed = make(map[int64]bool, len(a.contacts))
	for i, c := range a.contacts {
		a.avatars[i] = ui.LoadOrGenerateAvatar(c.Name, c.AvatarPath, ui.AvatarSize)
		if c.ChatID != 0 {
			a.allowed[c.ChatID] = true
		}
	}
	if a.selected >= len(a.contacts) {
		a.selected = 0
	}
}

func (a *App) refreshSetupQRLocked() {
	port := a.cfg.WebSetupPort
	if port <= 0 {
		port = 8080
	}
	urlStr := fmt.Sprintf("http://%s:%d", mesh.DetectLANIP(), port)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.setupURL == urlStr && a.setupQR != nil {
		return
	}
	a.setupURL = urlStr
	if qr, err := ui.EncodeQR(urlStr); err == nil {
		a.setupQR = qr
	}
}

// Run executes the main event, render, and background sync loops until quit or ctx cancellation.
func (a *App) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if !a.mock {
		a.wifiOnline = checkNetInterface(a.cfg.WiFiInterface)
		go a.runOutboxWorker(runCtx)
		go a.runPollWorker(runCtx)
		go a.runNetAndPresenceMonitor(runCtx)
	}

	a.presentNow()

	renderTicker := time.NewTicker(30 * time.Millisecond)
	defer renderTicker.Stop()

	events := a.backend.Events()
	for {
		select {
		case <-runCtx.Done():
			a.shutdownMedia()
			return nil
		case ev, ok := <-events:
			if !ok {
				a.shutdownMedia()
				return nil
			}
			if a.HandleEvent(ev) {
				a.shutdownMedia()
				return nil
			}
			a.presentNow()
		case <-a.dirtyCh:
			a.presentNow()
		case <-renderTicker.C:
			a.checkRecordTimeout()
			a.mu.Lock()
			needsAnim := a.recording || a.player.IsPlaying() || (a.toast != "" && time.Now().After(a.toastUntil))
			if a.toast != "" && time.Now().After(a.toastUntil) {
				a.toast = ""
			}
			a.tick++
			a.mu.Unlock()
			if needsAnim {
				a.presentNow()
			}
		}
	}
}

// HandleEvent processes one normalized input event and returns true if the app should exit.
func (a *App) HandleEvent(ev display.Event) bool {
	switch ev.Kind {
	case display.EventQuit:
		return true

	case display.EventSetup:
		a.mu.Lock()
		if !a.recording {
			a.setupMode = !a.setupMode
		}
		a.mu.Unlock()
		a.refreshSetupQRLocked()

	case display.EventLeft:
		a.mu.Lock()
		if !a.recording && !a.setupMode && len(a.contacts) > 0 {
			a.player.Stop()
			a.selected = (a.selected - 1 + len(a.contacts)) % len(a.contacts)
		}
		a.mu.Unlock()

	case display.EventRight:
		a.mu.Lock()
		if !a.recording && !a.setupMode && len(a.contacts) > 0 {
			a.player.Stop()
			a.selected = (a.selected + 1) % len(a.contacts)
		}
		a.mu.Unlock()

	case display.EventTalkDown:
		a.mu.Lock()
		inSetup := a.setupMode
		a.mu.Unlock()
		if !inSetup {
			a.startRecording()
		}

	case display.EventTalkUp:
		a.stopRecording()

	case display.EventPlay:
		a.mu.Lock()
		inSetup := a.setupMode
		a.mu.Unlock()
		if !inSetup {
			a.togglePlayback()
		}

	case display.EventPlayTogether:
		a.mu.Lock()
		inSetup := a.setupMode
		a.mu.Unlock()
		if !inSetup {
			a.toggleNetplay()
		}

	case display.EventMockIncoming:
		if a.mock && len(a.contacts) > 0 {
			a.simulateIncoming()
		}
	}
	return false
}

func (a *App) startRecording() {
	a.mu.Lock()
	if a.recording || len(a.contacts) == 0 {
		a.mu.Unlock()
		return
	}
	a.player.Stop()
	if err := a.rec.Start(a.store.OutboxDir()); err != nil {
		a.setToastLocked("MIC ERROR", 2500*time.Millisecond)
		a.mu.Unlock()
		return
	}
	a.recording = true
	a.toast = ""
	a.mu.Unlock()
}

func (a *App) stopRecording() {
	a.mu.Lock()
	if !a.recording {
		a.mu.Unlock()
		return
	}
	a.recording = false
	sel := a.selected
	contact := a.contacts[sel]
	online := a.wifiOnline
	hasTG := a.tg != nil && a.cfg.BotToken != ""
	hasMesh := a.mesh != nil
	a.mu.Unlock()

	filePath, durMs, err := a.rec.Stop()
	if err != nil {
		a.setToast("RECORD ERROR", 2500*time.Millisecond)
		return
	}
	if durMs < a.cfg.RecordMinMs || filePath == "" {
		if filePath != "" {
			_ = os.Remove(filePath)
		}
		a.setToast("HOLD LONGER TO TALK", 2000*time.Millisecond)
		return
	}

	durSec := (durMs + 500) / 1000
	if durSec < 1 {
		durSec = 1
	}
	if _, err := a.store.EnqueueForContact(contact.QueueKey(), contact.PublicKey, filePath, durSec); err != nil {
		a.setToast("SAVE ERROR", 2500*time.Millisecond)
		return
	}

	if a.mock {
		a.setToast(fmt.Sprintf("SENT TO %s!", strings.ToUpper(contact.Name)), 2200*time.Millisecond)
		return
	}

	if (contact.IsHandheld() && hasMesh) || (online && hasTG) {
		a.setToast("SENDING...", 2000*time.Millisecond)
		a.triggerOutbox()
	} else {
		a.setToast("SAVED OFFLINE", 2600*time.Millisecond)
	}
}

func (a *App) togglePlayback() {
	a.mu.Lock()
	if a.recording || len(a.contacts) == 0 {
		a.mu.Unlock()
		return
	}
	if a.player.IsPlaying() {
		a.player.Stop()
		a.mu.Unlock()
		return
	}
	contact := a.contacts[a.selected]
	a.mu.Unlock()

	qKey := contact.QueueKey()
	msg, ok := a.store.Latest(qKey)
	if !ok {
		a.setToast("NO MESSAGES YET", 1800*time.Millisecond)
		return
	}
	if !a.mock {
		if _, err := os.Stat(msg.FilePath); err != nil {
			a.setToast("AUDIO FILE MISSING", 2000*time.Millisecond)
			return
		}
	}

	_ = a.store.MarkRead(qKey)
	err := a.player.Play(msg.FilePath, msg.DurationSec, func() {
		a.markDirty()
	})
	if err != nil {
		a.setToast("PLAYBACK ERROR", 2200*time.Millisecond)
	}
}

func (a *App) toggleNetplay() {
	a.mu.Lock()
	if a.recording || len(a.contacts) == 0 {
		a.mu.Unlock()
		return
	}
	contact := a.contacts[a.selected]
	mNode := a.mesh
	netPort := a.cfg.NetplayPort
	raCmd := a.cfg.RetroArchCmd
	isMock := a.mock
	if isMock {
		if !contact.IsHandheld() {
			a.setToastLocked("SELECT HANDHELD FRIEND", 2000*time.Millisecond)
			a.mu.Unlock()
			return
		}
		a.mockNetplay = !a.mockNetplay
		if a.mockNetplay {
			a.setToastLocked(fmt.Sprintf("NETPLAY READY -> 127.0.0.1:%d", netPort), 2500*time.Millisecond)
		} else {
			a.setToastLocked("NETPLAY STOPPED", 1800*time.Millisecond)
		}
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	if !contact.IsHandheld() || mNode == nil {
		a.setToast("SELECT A PAIRED HANDHELD", 2000*time.Millisecond)
		return
	}
	nt := mNode.Netplay()
	if nt.Status().Active {
		nt.Stop()
		a.setToast("NETPLAY STOPPED", 1800*time.Millisecond)
		return
	}
	if mNode.PeerPresence(contact.PublicKey) == mesh.PresenceOffline {
		a.setToast("FRIEND HANDHELD OFFLINE", 2200*time.Millisecond)
		return
	}
	if netPort <= 0 {
		netPort = mesh.DefaultNetplayPort
	}
	addr, err := nt.Start(contact.PublicKey, contact.Name, fmt.Sprintf("127.0.0.1:%d", netPort))
	if err != nil {
		a.setToast("NETPLAY PORT BUSY", 2500*time.Millisecond)
		return
	}
	a.setToast(fmt.Sprintf("NETPLAY READY -> CONNECT TO %s", addr), 3200*time.Millisecond)

	if strings.TrimSpace(raCmd) != "" {
		go func(cmdStr string) {
			parts := strings.Fields(cmdStr)
			if len(parts) > 0 {
				cmd := exec.Command(parts[0], parts[1:]...)
				_ = cmd.Start()
			}
		}(raCmd)
	}
}

func (a *App) simulateIncoming() {
	a.mu.Lock()
	idx := a.selected
	if len(a.contacts) > 1 {
		idx = (a.selected + 1) % len(a.contacts)
	}
	c := a.contacts[idx]
	a.mockMsgSeq++
	seq := a.mockMsgSeq
	a.mu.Unlock()

	_ = a.store.AddIncoming(relay.InboxMessage{
		MessageID:   seq,
		ChatID:      c.QueueKey(),
		PeerKey:     c.PublicKey,
		FilePath:    filepath.Join(a.store.InboxDir(), fmt.Sprintf("mock-%d.wav", seq)),
		DurationSec: 3,
		ReceivedAt:  time.Now(),
		Unread:      true,
	})
	a.setToast(fmt.Sprintf("NEW MESSAGE FROM %s", strings.ToUpper(c.Name)), 2500*time.Millisecond)
}

func (a *App) checkRecordTimeout() {
	a.mu.Lock()
	rec := a.recording
	a.mu.Unlock()
	if rec && a.rec.Elapsed() >= time.Duration(a.cfg.RecordMaxSeconds)*time.Second {
		a.stopRecording()
		a.markDirty()
	}
}

func (a *App) shutdownMedia() {
	a.mu.Lock()
	rec := a.recording
	a.recording = false
	mNode := a.mesh
	a.mu.Unlock()
	if rec {
		_, _, _ = a.rec.Stop()
	}
	a.player.Stop()
	if mNode != nil && mNode.Netplay() != nil {
		mNode.Netplay().Stop()
	}
}

// BuildViewState snapshots the current UI state for rendering.
func (a *App) BuildViewState() ui.ViewState {
	unreadMap := a.store.UnreadByContact()

	a.mu.Lock()
	defer a.mu.Unlock()

	cviews := make([]ui.ContactView, len(a.contacts))
	for i, c := range a.contacts {
		qKey := c.QueueKey()
		_, hasMsg := a.store.Latest(qKey)
		pres := ""
		if c.IsHandheld() {
			if a.mock {
				pres = string(mesh.PresenceLAN)
			} else if a.mesh != nil {
				pres = string(a.mesh.PeerPresence(c.PublicKey))
			} else {
				pres = string(mesh.PresenceOffline)
			}
		}
		cviews[i] = ui.ContactView{
			Name:       c.Name,
			ChatID:     c.ChatID,
			PublicKey:  c.PublicKey,
			IsHandheld: c.IsHandheld(),
			Presence:   pres,
			Avatar:     a.avatars[i],
			Unread:     unreadMap[qKey],
			HasMessage: hasMsg,
		}
	}

	queued := 0
	if !a.mock {
		queued = a.store.PendingCount()
	}

	var setupPIN, setupIPv6 string
	var npActive bool
	var npPeer, npAddr string
	if a.mesh != nil {
		setupPIN = a.mesh.PairingPIN()
		setupIPv6 = a.mesh.YggIPv6()
		st := a.mesh.Netplay().Status()
		npActive = st.Active
		npPeer = st.PeerName
		npAddr = st.ListenAddr
	} else if a.mock && a.mockNetplay {
		npActive = true
		if len(a.contacts) > 0 && a.selected < len(a.contacts) {
			npPeer = a.contacts[a.selected].Name
		}
		npAddr = fmt.Sprintf("127.0.0.1:%d", a.cfg.NetplayPort)
	}

	bands, peaks := a.rec.Equalizer(ui.WaveformBars)
	return ui.ViewState{
		Width:            a.width,
		Height:           a.height,
		Background:       a.bg,
		Contacts:         cviews,
		Selected:         a.selected,
		Recording:        a.recording,
		Playing:          a.player.IsPlaying(),
		RecLevel:         a.rec.Level(),
		RecWaveform:      bands,
		RecPeaks:         peaks,
		RecElapsed:       a.rec.Elapsed(),
		PlayProgress:     a.player.Progress(),
		WiFiOnline:       a.wifiOnline,
		Syncing:          a.syncing,
		QueuedCount:      queued,
		Toast:            a.toast,
		MockMode:         a.mock,
		Tick:             a.tick,
		SetupMode:        a.setupMode,
		SetupURL:         a.setupURL,
		SetupPIN:         setupPIN,
		SetupIPv6:        setupIPv6,
		SetupHasContacts: len(a.contacts) > 0,
		SetupQR:          a.setupQR,
		NetplayActive:    npActive,
		NetplayPeer:      npPeer,
		NetplayAddr:      npAddr,
	}
}

func (a *App) presentNow() {
	frame := ui.RenderFrame(a.BuildViewState())
	_ = a.backend.Present(frame)
}

func (a *App) setToast(msg string, d time.Duration) {
	a.mu.Lock()
	a.setToastLocked(msg, d)
	a.mu.Unlock()
}

func (a *App) setToastLocked(msg string, d time.Duration) {
	a.toast = msg
	a.toastUntil = time.Now().Add(d)
}

func (a *App) markDirty() {
	select {
	case a.dirtyCh <- struct{}{}:
	default:
	}
}

func (a *App) triggerOutbox() {
	select {
	case a.txTrigger <- struct{}{}:
	default:
	}
}

func (a *App) deliverOutboxItem(ctx context.Context, item relay.OutboxItem) error {
	a.mu.Lock()
	mNode := a.mesh
	tg := a.tg
	a.mu.Unlock()

	if item.PeerKey != "" && mNode != nil {
		err := mNode.SendVoice(ctx, item.PeerKey, item.FilePath, item.DurationSec)
		if err == nil {
			return nil
		}
		if item.ChatID > 0 && tg != nil {
			return tg.SendVoice(ctx, item.ChatID, item.FilePath, item.DurationSec)
		}
		return err
	}
	if item.ChatID > 0 && tg != nil {
		return tg.SendVoice(ctx, item.ChatID, item.FilePath, item.DurationSec)
	}
	return fmt.Errorf("no available transport for outbox item %s", item.ID)
}

func (a *App) runOutboxWorker(ctx context.Context) {
	a.store.RunWorker(ctx, func(ctx context.Context, item relay.OutboxItem) error {
		a.mu.Lock()
		a.syncing = true
		a.mu.Unlock()
		a.markDirty()

		err := a.deliverOutboxItem(ctx, item)

		a.mu.Lock()
		a.syncing = false
		if err == nil {
			a.wifiOnline = true
		}
		a.mu.Unlock()
		return err
	}, a.txTrigger, func(item relay.OutboxItem) {
		a.setToast("SENT!", 2000*time.Millisecond)
		a.markDirty()
	}, func(item relay.OutboxItem, err error) {
		a.mu.Lock()
		a.wifiOnline = checkNetInterface(a.cfg.WiFiInterface)
		a.mu.Unlock()
		a.markDirty()
	})
}

func (a *App) runPollWorker(ctx context.Context) {
	for ctx.Err() == nil {
		a.mu.Lock()
		tg := a.tg
		pollTimeout := a.cfg.PollTimeoutSeconds
		a.mu.Unlock()

		if tg == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}

		offset := a.store.UpdateOffset()
		updates, err := tg.GetUpdates(ctx, offset, pollTimeout)
		if err != nil {
			a.mu.Lock()
			a.wifiOnline = checkNetInterface(a.cfg.WiFiInterface)
			a.mu.Unlock()
			a.markDirty()

			select {
			case <-ctx.Done():
				return
			case <-time.After(4 * time.Second):
				continue
			}
		}

		a.mu.Lock()
		wasOffline := !a.wifiOnline
		a.wifiOnline = true
		a.mu.Unlock()
		if wasOffline {
			a.triggerOutbox()
			a.markDirty()
		}

		var maxID int64
		for _, u := range updates {
			if u.UpdateID >= maxID {
				maxID = u.UpdateID + 1
			}
			a.processUpdate(ctx, u)
		}
		if maxID > offset {
			_ = a.store.SetUpdateOffset(maxID)
		}
	}
}

func (a *App) processUpdate(ctx context.Context, u relay.Update) {
	if u.Message == nil {
		return
	}
	chatID := u.Message.Chat.ID
	a.mu.Lock()
	allowed := a.allowed[chatID]
	tg := a.tg
	a.mu.Unlock()
	if !allowed || tg == nil {
		return
	}
	voice := u.Message.Voice
	ext := ".ogg"
	if voice == nil {
		voice = u.Message.Audio
		ext = ".mp3"
	}
	if voice == nil || voice.FileID == "" {
		return
	}

	dest := filepath.Join(a.store.InboxDir(), fmt.Sprintf("in-%d-%d%s", chatID, u.Message.MessageID, ext))
	if err := tg.DownloadFile(ctx, voice.FileID, dest); err != nil {
		return
	}
	_ = a.store.AddIncoming(relay.InboxMessage{
		MessageID:   u.Message.MessageID,
		ChatID:      chatID,
		FilePath:    dest,
		DurationSec: voice.Duration,
		ReceivedAt:  time.Now().UTC(),
		Unread:      true,
	})
	a.setToast("NEW VOICE MESSAGE!", 2500*time.Millisecond)
	a.markDirty()
}

func (a *App) runNetAndPresenceMonitor(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			up := checkNetInterface(a.cfg.WiFiInterface)
			a.mu.Lock()
			changed := up != a.wifiOnline
			wasDown := !a.wifiOnline
			a.wifiOnline = up
			mNode := a.mesh
			contacts := append([]config.Contact(nil), a.contacts...)
			a.mu.Unlock()

			if up && wasDown {
				a.triggerOutbox()
			}

			if mNode != nil {
				for _, c := range contacts {
					if !c.IsHandheld() {
						continue
					}
					_ = mNode.PingPeer(c.PublicKey)
					p := mNode.PeerPresence(c.PublicKey)
					a.mu.Lock()
					if a.lastPres[c.PublicKey] != p {
						a.lastPres[c.PublicKey] = p
						changed = true
					}
					a.mu.Unlock()
				}
			}

			if changed {
				a.markDirty()
			}
		}
	}
}

func checkNetInterface(iface string) bool {
	if iface == "" {
		iface = "wlan0"
	}
	data, err := os.ReadFile(filepath.Join("/sys/class/net", iface, "operstate"))
	if err == nil && strings.TrimSpace(string(data)) == "up" {
		return true
	}
	matches, _ := filepath.Glob("/sys/class/net/*/operstate")
	for _, p := range matches {
		base := filepath.Base(filepath.Dir(p))
		if base == "lo" {
			continue
		}
		if d, e := os.ReadFile(p); e == nil && strings.TrimSpace(string(d)) == "up" {
			return true
		}
	}
	return false
}
