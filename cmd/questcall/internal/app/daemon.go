package app

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Is0cre/questcall/cmd/questcall/internal/audio"
	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
)

// NewDaemon constructs a headless QuestCall coordinator for --daemon mode without
// initializing any display backend, framebuffer/Wayland surface, evdev input, or mic recorder,
// while enabling audio notification chimes on incoming voice messages.
func NewDaemon(cfg config.Config, contacts []config.Contact, store *relay.Store, tg *relay.Client) *App {
	return NewDaemonWithChime(cfg, contacts, store, tg, false)
}

// NewDaemonWithChime constructs a headless QuestCall coordinator with configurable
// mock audio playback (used by unit tests to avoid spawning external audio players).
func NewDaemonWithChime(cfg config.Config, contacts []config.Contact, store *relay.Store, tg *relay.Client, mockAudio bool) *App {
	a := &App{
		cfg:           cfg,
		store:         store,
		tg:            tg,
		player:        audio.NewPlayer(cfg.AudioPlaybackDevice, mockAudio),
		daemon:        true,
		wifiOnline:    checkNetInterface(cfg.WiFiInterface),
		lastPres:      make(map[string]mesh.Presence),
		clipSelection: make(map[int64]int64),
		txTrigger:     make(chan struct{}, 4),
		dirtyCh:       make(chan struct{}, 16),
	}
	a.applyContactsLocked(contacts)
	return a
}

// StartNetplayPeer resolves a paired handheld contact by public key or name and
// binds the local RetroArch Netplay tunnel on 127.0.0.1:<NetplayPort>.
func (a *App) StartNetplayPeer(peerRef string) (string, error) {
	ref := strings.TrimSpace(peerRef)
	if ref == "" {
		return "", fmt.Errorf("netplay peer reference cannot be empty")
	}

	a.mu.Lock()
	mNode := a.mesh
	netPort := a.cfg.NetplayPort
	contacts := append([]config.Contact(nil), a.contacts...)
	a.mu.Unlock()

	if mNode == nil {
		return "", fmt.Errorf("mesh node is not initialized")
	}
	if netPort <= 0 {
		netPort = mesh.DefaultNetplayPort
	}

	var matched *config.Contact
	for i := range contacts {
		c := contacts[i]
		if !c.IsHandheld() {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(c.PublicKey), ref) || strings.EqualFold(strings.TrimSpace(c.Name), ref) {
			matched = &c
			break
		}
	}
	if matched == nil {
		return "", fmt.Errorf("paired handheld peer %q not found in contacts", peerRef)
	}

	listenAddr := fmt.Sprintf("127.0.0.1:%d", netPort)
	boundAddr, err := mNode.Netplay().Start(matched.PublicKey, matched.Name, listenAddr)
	if err != nil {
		return "", err
	}
	return boundAddr, nil
}

// RunDaemon keeps background outbox delivery, optional Telegram inbox polling,
// and Yggdrasil presence/peering active until ctx is canceled.
func (a *App) RunDaemon(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	workers := []func(context.Context){
		a.runOutboxWorker,
		a.runPollWorker,
		a.runNetAndPresenceMonitor,
	}
	for _, fn := range workers {
		wg.Add(1)
		go func(worker func(context.Context)) {
			defer wg.Done()
			worker(runCtx)
		}(fn)
	}

	<-ctx.Done()
	cancel()
	wg.Wait()
	a.shutdownMedia()
	return nil
}
