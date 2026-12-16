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

// SetupServerController manages the on-demand Admin Setup HTTP listener lifecycle.
type SetupServerController interface {
	Start() (string, error)
	Close() error
	IsRunning() bool
	LastActivity() time.Time
}

type channelEntry struct {
	contact    config.Contact
	avatar     *image.RGBA
	isGroup    bool
	groupCount int
}

func (ch channelEntry) queueKey() int64 {
	if ch.isGroup {
		return config.GroupQueueKey
	}
	return ch.contact.QueueKey()
}

// App coordinates UI rendering, gamepad events, audio capture/playback,
// embedded Yggdrasil P2P mesh, RetroArch Netplay tunnel, and Telegram fallback sync.
type App struct {
	cfg         config.Config
	contacts    []config.Contact
	avatars     []*image.RGBA
	channels    []channelEntry
	groupAvatar *image.RGBA
	bg          *image.RGBA
	allowed  map[int64]bool
	store    *relay.Store
	tg       *relay.Client
	mesh     *mesh.Node
	setupSrv SetupServerController
	rec      *audio.Recorder
	player   *audio.Player
	backend  display.Backend
	width    int
	height   int
	mock     bool
	daemon   bool

	mu               sync.Mutex
	selected         int
	recording        bool
	toast            string
	toastUntil       time.Time
	wifiOnline       bool
	syncing          bool
	tick             int
	mockMsgSeq       int64
	setupMode        bool
	setupEnteredAt   time.Time
	setupIdleTimeout time.Duration
	setupURL         string
	setupQR          *ui.QRCode
	mockNetplay      bool
	lastPres         map[string]mesh.Presence
	clipSelection         map[int64]int64
	clipMenuOpen          bool
	playingQueueKey       int64
	playingMsgID          int64
	txTrigger             chan struct{}
	dirtyCh               chan struct{}
	netplayCmdOnce        bool
	backgroundRequested   bool
	backgroundNetplayPeer string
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
		lastPres:      make(map[string]mesh.Presence),
		clipSelection: make(map[int64]int64),
		txTrigger:     make(chan struct{}, 4),
		dirtyCh:       make(chan struct{}, 16),
		groupAvatar:   ui.LoadOrGenerateAvatar("GROUP", "preset:group", ui.AvatarSize),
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
	a.syncMeshConfig()
	a.refreshSetupQRLocked()
}

// SetSetupServer attaches the on-demand Admin Setup HTTP server and idle shutdown timeout.
func (a *App) SetSetupServer(srv SetupServerController, idleTimeout time.Duration) {
	if idleTimeout <= 0 {
		idleTimeout = 10 * time.Minute
	}
	a.mu.Lock()
	a.setupSrv = srv
	a.setupIdleTimeout = idleTimeout
	want := a.setupMode
	a.mu.Unlock()
	a.syncSetupServer(want)
}

func (a *App) syncSetupServer(wantActive bool) {
	a.mu.Lock()
	srv := a.setupSrv
	if wantActive {
		a.setupEnteredAt = time.Now()
	}
	a.mu.Unlock()
	if srv == nil {
		return
	}
	if wantActive {
		if !srv.IsRunning() {
			if _, err := srv.Start(); err != nil {
				a.setToast("ADMIN SETUP PORT ERROR", 2500*time.Millisecond)
			}
		}
		return
	}
	if srv.IsRunning() {
		_ = srv.Close()
	}
}

func (a *App) checkSetupIdleTimeout() {
	a.mu.Lock()
	if !a.setupMode || a.setupSrv == nil || a.setupIdleTimeout <= 0 {
		a.mu.Unlock()
		return
	}
	srv := a.setupSrv
	enteredAt := a.setupEnteredAt
	timeout := a.setupIdleTimeout
	a.mu.Unlock()

	if !srv.IsRunning() {
		return
	}
	lastActive := srv.LastActivity()
	if enteredAt.After(lastActive) {
		lastActive = enteredAt
	}
	if !lastActive.IsZero() && time.Since(lastActive) >= timeout {
		_ = srv.Close()
		a.mu.Lock()
		if a.setupMode {
			a.setupMode = false
			a.setToastLocked("ADMIN SETUP CLOSED (IDLE)", 2500*time.Millisecond)
		}
		a.mu.Unlock()
		a.markDirty()
	}
}

func (a *App) syncMeshConfig() {
	a.mu.Lock()
	mNode := a.mesh
	broadcast := a.cfg.BroadcastLANName
	groupEnabled := a.cfg.GroupChatEnabled
	groupMembers := append([]string(nil), a.cfg.GroupMembers...)
	pubKeys := make([]string, 0, len(a.contacts))
	for _, c := range a.contacts {
		if c.IsHandheld() {
			pubKeys = append(pubKeys, c.PublicKey)
		}
	}
	a.mu.Unlock()
	if mNode != nil {
		mNode.SetAllowedPeers(pubKeys)
		mNode.SetBroadcastLANName(broadcast)
		mNode.SetGroupConfig(groupEnabled, groupMembers)
	}
}

// SetSetupMode switches the QR Admin Setup screen on or off and toggles the setup HTTP listener.
func (a *App) SetSetupMode(enabled bool) {
	a.mu.Lock()
	a.setupMode = enabled
	a.mu.Unlock()
	a.syncSetupServer(enabled)
	a.refreshSetupQRLocked()
	a.markDirty()
}

// UpdateConfig hot-reloads configuration, contacts, and Telegram credentials after websetup edits.
func (a *App) UpdateConfig(cfg config.Config, contacts []config.Contact) {
	a.mu.Lock()
	a.cfg = cfg
	a.applyContactsLocked(contacts)
	if a.rec != nil {
		a.rec.SetCaptureDevice(cfg.AudioCaptureDevice)
	}
	if !a.mock && strings.TrimSpace(cfg.BotToken) != "" && cfg.BotToken != "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN" {
		if a.tg == nil || a.tg.Token != cfg.BotToken {
			a.tg = relay.NewClient(cfg.BotToken)
		}
	}
	a.setToastLocked("SETUP SAVED!", 2200*time.Millisecond)
	a.mu.Unlock()
	a.syncMeshConfig()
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
	groupEnabled := a.cfg.GroupChatEnabled
	inGroup := false
	if v.IsGroup && groupEnabled {
		for _, k := range config.NormalizeGroupMembers(a.cfg.GroupMembers) {
			if strings.EqualFold(k, v.SenderPubHex) {
				inGroup = true
				break
			}
		}
	}
	a.mu.Unlock()

	if matched == nil {
		_ = os.Remove(v.FilePath)
		return
	}
	if v.IsGroup {
		if !groupEnabled || !inGroup {
			_ = os.Remove(v.FilePath)
			return
		}
		_ = a.store.AddIncoming(relay.InboxMessage{
			MessageID:   time.Now().UnixNano(),
			ChatID:      config.GroupQueueKey,
			PeerKey:     v.SenderPubHex,
			Sender:      matched.Name,
			FilePath:    v.FilePath,
			DurationSec: v.DurationSec,
			ReceivedAt:  v.ReceivedAt,
			Unread:      true,
		})
		a.notifyIncomingVoice()
		a.setToast(fmt.Sprintf("GROUP: %s", strings.ToUpper(matched.Name)), 2500*time.Millisecond)
		a.markDirty()
		return
	}
	_ = a.store.AddIncoming(relay.InboxMessage{
		MessageID:   time.Now().UnixNano(),
		ChatID:      matched.QueueKey(),
		PeerKey:     v.SenderPubHex,
		Sender:      matched.Name,
		FilePath:    v.FilePath,
		DurationSec: v.DurationSec,
		ReceivedAt:  v.ReceivedAt,
		Unread:      true,
	})
	a.notifyIncomingVoice()
	a.setToast(fmt.Sprintf("VOICE FROM %s", strings.ToUpper(matched.Name)), 2500*time.Millisecond)
	a.markDirty()
}

func (a *App) applyContactsLocked(contacts []config.Contact) {
	a.contacts = append([]config.Contact(nil), contacts...)
	a.avatars = make([]*image.RGBA, len(a.contacts))
	a.allowed = make(map[int64]bool, len(a.contacts))
	a.channels = make([]channelEntry, 0, len(a.contacts)+1)
	for i, c := range a.contacts {
		var av *image.RGBA
		if !a.daemon {
			av = ui.LoadOrGenerateAvatar(c.Name, c.AvatarPath, ui.AvatarSize)
		}
		a.avatars[i] = av
		a.channels = append(a.channels, channelEntry{
			contact: c,
			avatar:  av,
		})
		if c.ChatID != 0 {
			a.allowed[c.ChatID] = true
		}
	}
	if groupMembers := a.cfg.AuthorizedGroupContacts(a.contacts); len(groupMembers) > 0 {
		if !a.daemon && a.groupAvatar == nil {
			a.groupAvatar = ui.LoadOrGenerateAvatar("GROUP", "preset:group", ui.AvatarSize)
		}
		a.channels = append(a.channels, channelEntry{
			contact: config.Contact{
				Name:   "GROUP",
				ChatID: config.GroupQueueKey,
			},
			avatar:     a.groupAvatar,
			isGroup:    true,
			groupCount: len(groupMembers),
		})
	}
	if a.selected >= len(a.channels) {
		a.selected = 0
	}
}

func (a *App) refreshSetupQRLocked() {
	if a.daemon {
		return
	}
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
			a.checkSetupIdleTimeout()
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
		var toggled bool
		var nextSetup bool
		a.mu.Lock()
		if !a.recording {
			a.setupMode = !a.setupMode
			toggled = true
			nextSetup = a.setupMode
		}
		a.mu.Unlock()
		if toggled {
			a.mu.Lock()
			if nextSetup {
				a.clipMenuOpen = false
			}
			a.mu.Unlock()
			a.syncSetupServer(nextSetup)
			a.refreshSetupQRLocked()
		}

	case display.EventLeft:
		a.mu.Lock()
		if !a.recording && !a.setupMode && len(a.channels) > 0 {
			a.clipMenuOpen = false
			a.selected = (a.selected - 1 + len(a.channels)) % len(a.channels)
			delete(a.clipSelection, a.channels[a.selected].queueKey())
		}
		a.mu.Unlock()

	case display.EventRight:
		a.mu.Lock()
		if !a.recording && !a.setupMode && len(a.channels) > 0 {
			a.clipMenuOpen = false
			a.selected = (a.selected + 1) % len(a.channels)
			delete(a.clipSelection, a.channels[a.selected].queueKey())
		}
		a.mu.Unlock()

	case display.EventUp:
		a.mu.Lock()
		inSetup := a.setupMode
		a.mu.Unlock()
		if !inSetup {
			a.navigateClipMenu(-1)
		}

	case display.EventDown:
		a.mu.Lock()
		inSetup := a.setupMode
		a.mu.Unlock()
		if !inSetup {
			a.navigateClipMenu(1)
		}

	case display.EventClipPrev:
		a.mu.Lock()
		inSetup := a.setupMode
		a.mu.Unlock()
		if !inSetup {
			a.stepSelectedClip(-1)
		}

	case display.EventClipNext:
		a.mu.Lock()
		inSetup := a.setupMode
		a.mu.Unlock()
		if !inSetup {
			a.stepSelectedClip(1)
		}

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
		if a.mock && len(a.channels) > 0 {
			a.simulateIncoming()
		}

	case display.EventBackground:
		a.mu.Lock()
		if a.recording {
			a.mu.Unlock()
			return false
		}
		a.backgroundRequested = true
		if a.mesh != nil && a.mesh.Netplay() != nil {
			if st := a.mesh.Netplay().Status(); st.Active && st.PeerPubHex != "" {
				a.backgroundNetplayPeer = st.PeerPubHex
			}
		}
		a.mu.Unlock()
		return true
	}
	return false
}

// BackgroundRequested reports whether the user asked to return to the OS/games while
// keeping QuestCall running in the background (--daemon).
func (a *App) BackgroundRequested() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.backgroundRequested
}

// BackgroundNetplayPeer returns the active Netplay peer public key captured when
// switching to background mode, if any.
func (a *App) BackgroundNetplayPeer() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.backgroundNetplayPeer
}

func (a *App) startRecording() {
	a.mu.Lock()
	if a.recording || len(a.channels) == 0 {
		a.mu.Unlock()
		return
	}
	a.clipMenuOpen = false
	a.playingQueueKey = 0
	a.playingMsgID = 0
	a.player.Stop()
	if err := a.rec.Start(a.store.OutboxDir()); err != nil {
		fmt.Fprintf(os.Stderr, "[app] startRecording failed: %v\n", err)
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
	if !a.recording || len(a.channels) == 0 {
		a.recording = false
		a.mu.Unlock()
		return
	}
	a.recording = false
	ch := a.channels[a.selected]
	cfg := a.cfg
	contacts := append([]config.Contact(nil), a.contacts...)
	online := a.wifiOnline
	hasTG := a.tg != nil && cfg.BotToken != ""
	hasMesh := a.mesh != nil
	a.mu.Unlock()

	filePath, durMs, err := a.rec.Stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[app] stopRecording failed: %v\n", err)
		a.setToast("RECORD ERROR", 2500*time.Millisecond)
		return
	}
	if durMs < cfg.RecordMinMs || filePath == "" {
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

	if ch.isGroup {
		members := cfg.AuthorizedGroupContacts(contacts)
		if len(members) == 0 {
			_ = os.Remove(filePath)
			a.setToast("GROUP DISABLED", 2200*time.Millisecond)
			return
		}
		enqueued := 0
		for idx, m := range members {
			stagedPath, serr := stageOutboxCopy(a.store.OutboxDir(), filePath, idx)
			if serr != nil {
				continue
			}
			if _, qerr := a.store.EnqueueGroupVoice(config.GroupQueueKey, m.PublicKey, stagedPath, durSec); qerr != nil {
				_ = os.Remove(stagedPath)
				continue
			}
			enqueued++
		}
		_ = os.Remove(filePath)
		if enqueued == 0 {
			a.setToast("SAVE ERROR", 2500*time.Millisecond)
			return
		}
		if a.mock {
			a.setToast(fmt.Sprintf("SENT TO GROUP (%d)!", enqueued), 2200*time.Millisecond)
			return
		}
		if hasMesh {
			a.setToast(fmt.Sprintf("SENDING TO %d...", enqueued), 2000*time.Millisecond)
			a.triggerOutbox()
		} else {
			a.setToast("MESH OFFLINE - SAVED", 2600*time.Millisecond)
		}
		return
	}

	contact := ch.contact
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

func stageOutboxCopy(outboxDir, srcPath string, idx int) (string, error) {
	ext := filepath.Ext(srcPath)
	if ext == "" {
		ext = ".wav"
	}
	base := strings.TrimSuffix(filepath.Base(srcPath), ext)
	dst := filepath.Join(outboxDir, fmt.Sprintf("%s-g%d%s", base, idx, ext))
	if err := os.Link(srcPath, dst); err == nil {
		return dst, nil
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return "", err
	}
	return dst, nil
}

func (a *App) selectedClipForContact(qKey int64) (relay.InboxMessage, int, int, bool) {
	clips := a.store.Clips(qKey)
	if len(clips) == 0 {
		return relay.InboxMessage{}, 0, 0, false
	}
	a.mu.Lock()
	wantedID := a.clipSelection[qKey]
	a.mu.Unlock()

	idx := 0
	if wantedID != 0 {
		for i, c := range clips {
			if c.MessageID == wantedID {
				idx = i
				break
			}
		}
	}
	return clips[idx], idx + 1, len(clips), true
}

func (a *App) navigateClipMenu(delta int) {
	a.mu.Lock()
	if a.recording || len(a.channels) == 0 {
		a.mu.Unlock()
		return
	}
	ch := a.channels[a.selected]
	wasOpen := a.clipMenuOpen
	a.mu.Unlock()

	qKey := ch.queueKey()
	clips := a.store.Clips(qKey)
	if len(clips) == 0 {
		a.mu.Lock()
		a.clipMenuOpen = false
		a.mu.Unlock()
		a.setToast("NO MESSAGES YET", 1800*time.Millisecond)
		return
	}

	_, curOneBased, _, _ := a.selectedClipForContact(qKey)
	curIdx := curOneBased - 1

	var nextIdx int
	nextOpen := true
	if !wasOpen {
		if delta > 0 && curIdx+1 < len(clips) {
			nextIdx = curIdx + 1
		} else {
			nextIdx = curIdx
		}
	} else {
		nextIdx = curIdx + delta
		if nextIdx < 0 {
			nextIdx = 0
		} else if nextIdx >= len(clips) {
			nextOpen = false
		}
	}

	a.mu.Lock()
	a.clipMenuOpen = nextOpen
	if nextOpen {
		a.clipSelection[qKey] = clips[nextIdx].MessageID
	}
	a.mu.Unlock()
}

func (a *App) stepSelectedClip(delta int) {
	a.mu.Lock()
	if a.recording || len(a.channels) == 0 {
		a.mu.Unlock()
		return
	}
	ch := a.channels[a.selected]
	menuOpen := a.clipMenuOpen
	a.mu.Unlock()

	qKey := ch.queueKey()
	clips := a.store.Clips(qKey)
	if len(clips) == 0 {
		a.setToast("NO MESSAGES YET", 1800*time.Millisecond)
		return
	}

	_, curOneBased, total, _ := a.selectedClipForContact(qKey)
	curIdx := curOneBased - 1
	nextIdx := (curIdx + delta + total) % total
	chosen := clips[nextIdx]

	a.mu.Lock()
	a.clipSelection[qKey] = chosen.MessageID
	playing := a.player.IsPlaying()
	a.mu.Unlock()

	if menuOpen {
		return
	}
	statusTag := ""
	if chosen.Unread && !playing {
		statusTag = " NEW"
	}
	if ch.isGroup && strings.TrimSpace(chosen.Sender) != "" {
		a.setToast(fmt.Sprintf("CLIP %d/%d %s%s", nextIdx+1, total, strings.ToUpper(chosen.Sender), statusTag), 1800*time.Millisecond)
	} else {
		a.setToast(fmt.Sprintf("CLIP %d/%d%s", nextIdx+1, total, statusTag), 1800*time.Millisecond)
	}
}

func (a *App) togglePlayback() {
	a.mu.Lock()
	if a.recording || len(a.channels) == 0 {
		a.mu.Unlock()
		return
	}
	ch := a.channels[a.selected]
	menuOpen := a.clipMenuOpen
	playing := a.player.IsPlaying()
	playingKey := a.playingQueueKey
	playingID := a.playingMsgID
	if !menuOpen && playing {
		a.playingQueueKey = 0
		a.playingMsgID = 0
		a.player.Stop()
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	qKey := ch.queueKey()
	var msg relay.InboxMessage
	var hasUnread bool
	if menuOpen {
		var ok bool
		msg, _, _, ok = a.selectedClipForContact(qKey)
		if !ok {
			a.setToast("NO MESSAGES YET", 1800*time.Millisecond)
			return
		}
		if playing && playingKey == qKey && playingID == msg.MessageID {
			a.mu.Lock()
			a.playingQueueKey = 0
			a.playingMsgID = 0
			a.player.Stop()
			a.mu.Unlock()
			return
		}
	} else {
		msg, hasUnread = a.store.OldestUnread(qKey)
		if !hasUnread {
			var ok bool
			msg, _, _, ok = a.selectedClipForContact(qKey)
			if !ok {
				a.setToast("NO MESSAGES YET", 1800*time.Millisecond)
				return
			}
		}
	}
	if !a.mock {
		if _, err := os.Stat(msg.FilePath); err != nil {
			a.setToast("AUDIO FILE MISSING", 2000*time.Millisecond)
			return
		}
	}

	a.mu.Lock()
	if menuOpen || hasUnread {
		a.clipSelection[qKey] = msg.MessageID
	}
	a.playingQueueKey = qKey
	a.playingMsgID = msg.MessageID
	a.mu.Unlock()

	_ = a.store.MarkMessageRead(qKey, msg.MessageID)
	playedKey, playedID := qKey, msg.MessageID
	err := a.player.Play(msg.FilePath, msg.DurationSec, func() {
		a.mu.Lock()
		if a.playingQueueKey == playedKey && a.playingMsgID == playedID {
			a.playingQueueKey = 0
			a.playingMsgID = 0
		}
		a.mu.Unlock()
		a.markDirty()
	})
	if err != nil {
		a.mu.Lock()
		if a.playingQueueKey == playedKey && a.playingMsgID == playedID {
			a.playingQueueKey = 0
			a.playingMsgID = 0
		}
		a.mu.Unlock()
		a.setToast("PLAYBACK ERROR", 2200*time.Millisecond)
	}
}

func (a *App) notifyIncomingVoice() {
	if a.player == nil {
		return
	}
	a.mu.Lock()
	recording := a.recording
	a.mu.Unlock()
	if recording || a.player.IsPlaying() {
		return
	}
	a.player.PlayChime()
}

func (a *App) toggleNetplay() {
	a.mu.Lock()
	if a.recording || len(a.channels) == 0 {
		a.mu.Unlock()
		return
	}
	a.clipMenuOpen = false
	ch := a.channels[a.selected]
	mNode := a.mesh
	netPort := a.cfg.NetplayPort
	raCmd := a.cfg.RetroArchCmd
	isMock := a.mock
	if ch.isGroup {
		a.mu.Unlock()
		a.setToast("PICK A FRIEND FOR NETPLAY", 2200*time.Millisecond)
		return
	}
	contact := ch.contact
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
	if len(a.channels) > 1 {
		idx = (a.selected + 1) % len(a.channels)
	}
	ch := a.channels[idx]
	senderName := ch.contact.Name
	peerKey := ch.contact.PublicKey
	if ch.isGroup {
		if members := a.cfg.AuthorizedGroupContacts(a.contacts); len(members) > 0 {
			senderName = members[0].Name
			peerKey = members[0].PublicKey
		} else if len(a.contacts) > 0 {
			senderName = a.contacts[0].Name
		}
	}
	a.mockMsgSeq++
	seq := a.mockMsgSeq
	a.mu.Unlock()

	_ = a.store.AddIncoming(relay.InboxMessage{
		MessageID:   seq,
		ChatID:      ch.queueKey(),
		PeerKey:     peerKey,
		Sender:      senderName,
		FilePath:    filepath.Join(a.store.InboxDir(), fmt.Sprintf("mock-%d.wav", seq)),
		DurationSec: 3,
		ReceivedAt:  time.Now(),
		Unread:      true,
	})
	a.notifyIncomingVoice()
	if ch.isGroup {
		a.setToast(fmt.Sprintf("GROUP: %s", strings.ToUpper(senderName)), 2500*time.Millisecond)
	} else {
		a.setToast(fmt.Sprintf("NEW MESSAGE FROM %s", strings.ToUpper(senderName)), 2500*time.Millisecond)
	}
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
	a.clipMenuOpen = false
	a.playingQueueKey = 0
	a.playingMsgID = 0
	mNode := a.mesh
	srv := a.setupSrv
	a.mu.Unlock()
	if rec && a.rec != nil {
		_, _, _ = a.rec.Stop()
	}
	if a.player != nil {
		a.player.Stop()
	}
	if srv != nil && srv.IsRunning() {
		_ = srv.Close()
	}
	if mNode != nil && mNode.Netplay() != nil {
		mNode.Netplay().Stop()
	}
}

// BuildViewState snapshots the current UI state for rendering.
func (a *App) BuildViewState() ui.ViewState {
	unreadMap := a.store.UnreadByContact()

	a.mu.Lock()
	defer a.mu.Unlock()

	isPlaying := a.player != nil && a.player.IsPlaying()
	var selClips []relay.InboxMessage
	selClipIdx := 0
	var selChName string
	var selQKey int64

	cviews := make([]ui.ContactView, len(a.channels))
	for i, ch := range a.channels {
		c := ch.contact
		qKey := ch.queueKey()
		clips := a.store.Clips(qKey)
		clipTotal := len(clips)
		clipIdx := 0
		clipSender := ""
		if clipTotal > 0 {
			clipIdx = 1
			if wantedID := a.clipSelection[qKey]; wantedID != 0 {
				for idx, cl := range clips {
					if cl.MessageID == wantedID {
						clipIdx = idx + 1
						break
					}
				}
			}
			clipSender = clips[clipIdx-1].Sender
		}
		if i == a.selected {
			selClips = clips
			selClipIdx = clipIdx
			selChName = c.Name
			selQKey = qKey
		}
		hasMsg := clipTotal > 0
		pres := ""
		if !ch.isGroup && c.IsHandheld() {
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
			ChatID:     qKey,
			PublicKey:  c.PublicKey,
			IsHandheld: !ch.isGroup && c.IsHandheld(),
			IsGroup:    ch.isGroup,
			GroupCount: ch.groupCount,
			Presence:   pres,
			Avatar:     ch.avatar,
			Unread:     unreadMap[qKey],
			HasMessage: hasMsg,
			ClipIndex:  clipIdx,
			ClipTotal:  clipTotal,
			ClipSender: clipSender,
		}
	}

	clipMenuOpen := a.clipMenuOpen && !a.setupMode && !a.recording && len(selClips) > 0
	if len(selClips) == 0 {
		a.clipMenuOpen = false
	}
	var clipMenuItems []ui.ClipView
	clipMenuSelected := 0
	if clipMenuOpen {
		if selClipIdx > 0 {
			clipMenuSelected = selClipIdx - 1
		}
		clipMenuItems = make([]ui.ClipView, len(selClips))
		for idx, cl := range selClips {
			clipMenuItems[idx] = ui.ClipView{
				MessageID:   cl.MessageID,
				Index:       idx + 1,
				Total:       len(selClips),
				Sender:      cl.Sender,
				DurationSec: cl.DurationSec,
				ReceivedAt:  cl.ReceivedAt,
				Unread:      cl.Unread,
				Playing:     isPlaying && a.playingQueueKey == selQKey && a.playingMsgID == cl.MessageID,
			}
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
		if len(a.channels) > 0 && a.selected < len(a.channels) {
			npPeer = a.channels[a.selected].contact.Name
		}
		npAddr = fmt.Sprintf("127.0.0.1:%d", a.cfg.NetplayPort)
	}

	var recLevel float32
	var recElapsed time.Duration
	var bands, peaks []float32
	if a.rec != nil {
		recLevel = a.rec.Level()
		recElapsed = a.rec.Elapsed()
		bands, peaks = a.rec.Equalizer(ui.WaveformBars)
	}
	var playProg float32
	if a.player != nil {
		playProg = a.player.Progress()
	}
	return ui.ViewState{
		Width:            a.width,
		Height:           a.height,
		Background:       a.bg,
		Contacts:         cviews,
		Selected:         a.selected,
		Recording:        a.recording,
		Playing:          isPlaying,
		RecLevel:         recLevel,
		RecWaveform:      bands,
		RecPeaks:         peaks,
		RecElapsed:       recElapsed,
		PlayProgress:     playProg,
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
		ClipMenuOpen:     clipMenuOpen,
		ClipMenuTitle:    selChName,
		ClipMenuItems:    clipMenuItems,
		ClipMenuSelected: clipMenuSelected,
	}
}

func (a *App) presentNow() {
	if a.daemon || a.backend == nil {
		return
	}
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
	if a.daemon {
		return
	}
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

	if item.IsGroup {
		if item.PeerKey != "" && mNode != nil {
			return mNode.SendGroupVoice(ctx, item.PeerKey, item.FilePath, item.DurationSec)
		}
		return fmt.Errorf("group voice requires Yggdrasil mesh")
	}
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
	senderName := ""
	for _, c := range a.contacts {
		if c.ChatID == chatID {
			senderName = c.Name
			break
		}
	}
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
	alreadyCached := a.store.HasMessage(chatID, u.Message.MessageID)
	_ = a.store.AddIncoming(relay.InboxMessage{
		MessageID:   u.Message.MessageID,
		ChatID:      chatID,
		Sender:      senderName,
		FilePath:    dest,
		DurationSec: voice.Duration,
		ReceivedAt:  time.Now().UTC(),
		Unread:      true,
	})
	if !alreadyCached {
		a.notifyIncomingVoice()
	}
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
