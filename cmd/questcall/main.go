package main

import (
	"context"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/app"
	"github.com/Is0cre/questcall/cmd/questcall/internal/audio"
	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/display"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
	"github.com/Is0cre/questcall/cmd/questcall/internal/ui"
	"github.com/Is0cre/questcall/cmd/questcall/internal/websetup"
)

// Version identifies the QuestCall release version printed by --version.
var Version = "v0.2.0"

func main() {
	var (
		cfgPath       = flag.String("config", "/storage/.config/questcall/config.json", "Path to config.json")
		contactsPath  = flag.String("contacts", "/storage/.config/questcall/contacts.json", "Path to contacts.json")
		dataDirFlag   = flag.String("data-dir", "", "Override persistent data directory")
		bgDirFlag     = flag.String("bg-dir", "", "Override directory of app background images")
		bgFileFlag    = flag.String("bg-file", "", "Explicit app background PNG/JPG file")
		rotateFlag    = flag.String("rotate", "", "Framebuffer rotation override (auto|0|90|180|270)")
		widthFlag     = flag.Int("width", 0, "Override display/render width (e.g. 1280 or 640)")
		heightFlag    = flag.Int("height", 0, "Override display/render height (e.g. 720 or 480)")
		swapAB        = flag.Bool("swap-ab", false, "Swap A and B gamepad buttons")
		debugInput    = flag.Bool("debug-input", false, "Log raw input events to stderr")
		mockMode      = flag.Bool("mock", false, "Run in offline demo mode with mock contacts and audio")
		setupModeFlag = flag.Bool("setup", false, "Start directly on the QR Admin Setup screen")
		webPortFlag   = flag.Int("web-port", 0, "Override HTTP Admin Setup server port")
		testTelegram  = flag.Bool("test-telegram", false, "Validate config.json/contacts.json via Telegram getMe and exit")
		splashPath    = flag.String("splash", "", "Display a boot splash PNG and exit")
		splashDurSec  = flag.Int("duration", 2, "Seconds to keep --splash visible")
		renderPreview = flag.String("render-preview", "", "Render a preview PNG to path and exit")
		previewState  = flag.String("preview-state", "idle", "Preview state for --render-preview (idle|talking|playing|setup|netplay)")
		selfTest      = flag.Bool("self-test", false, "Run built-in verification checks and exit")
		showVersion   = flag.Bool("version", false, "Print QuestCall version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("questcall %s\n", Version)
		return
	}

	if *selfTest {
		if err := runSelfTest(*renderPreview, *bgDirFlag, *bgFileFlag, *previewState, *widthFlag, *heightFlag); err != nil {
			fmt.Fprintf(os.Stderr, "SELF-TEST FAILED: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("SELF-TEST OK")
		return
	}

	if *renderPreview != "" {
		w, h := *widthFlag, *heightFlag
		if w <= 0 || h <= 0 {
			w, h = ui.ScreenWidth, ui.ScreenHeight
		}
		if err := writePreviewPNG(*renderPreview, *bgDirFlag, *bgFileFlag, *previewState, w, h); err != nil {
			fmt.Fprintf(os.Stderr, "render-preview failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Wrote preview PNG: %s\n", *renderPreview)
		return
	}

	if *testTelegram {
		if err := runTestTelegram(*cfgPath, *contactsPath); err != nil {
			fmt.Fprintf(os.Stderr, "TELEGRAM TEST FAILED: %v\n", err)
			os.Exit(1)
		}
		return
	}

	rotate := *rotateFlag
	if rotate == "" {
		rotate = "auto"
	}

	if *splashPath != "" {
		if err := runSplash(*splashPath, *splashDurSec, rotate); err != nil {
			fmt.Fprintf(os.Stderr, "splash failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	cfg := config.DefaultConfig()
	var contacts []config.Contact
	if *mockMode {
		contacts = config.MockContacts()
		if *dataDirFlag == "" {
			cfg.DataDir = filepath.Join(os.TempDir(), "questcall-mock")
		}
	} else {
		loadedCfg, _, err := config.LoadOrInitConfig(*cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			os.Exit(1)
		}
		cfg = loadedCfg
		loadedContacts, err := config.LoadContactsOptional(*contactsPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			os.Exit(1)
		}
		contacts = loadedContacts
	}

	if *dataDirFlag != "" {
		cfg.DataDir = *dataDirFlag
		cfg.DeviceKeyPath = filepath.Join(cfg.DataDir, "device_key.json")
	}
	if *bgDirFlag != "" {
		cfg.BgDir = *bgDirFlag
	}
	if *bgFileFlag != "" {
		cfg.BgFile = *bgFileFlag
	}
	if *rotateFlag != "" {
		cfg.Rotate = *rotateFlag
	}
	if *swapAB {
		cfg.SwapAB = true
	}
	if *webPortFlag > 0 {
		cfg.WebSetupPort = *webPortFlag
	}

	store, err := relay.Open(cfg.DataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR open queue: %v\n", err)
		os.Exit(1)
	}

	backend, err := display.OpenBackendWithSize(*widthFlag, *heightFlag, cfg.Rotate, cfg.SwapAB, *debugInput, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR open display: %v\n", err)
		os.Exit(1)
	}
	defer backend.Close()

	var tgClient *relay.Client
	if !*mockMode && cfg.BotToken != "" && cfg.BotToken != "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN" {
		tgClient = relay.NewClient(cfg.BotToken)
	}

	application := app.New(cfg, contacts, store, tgClient, backend, *mockMode)

	var meshNode *mesh.Node
	var webSrv *websetup.Server
	if !*mockMode {
		id, idErr := mesh.LoadOrCreateIdentity(cfg.DeviceKeyPath)
		if idErr != nil {
			fmt.Fprintf(os.Stderr, "[mesh] identity disabled: %v\n", idErr)
		} else {
			peers := append([]string(nil), cfg.YggdrasilPeers...)
			var allowedPeers []string
			for _, c := range contacts {
				if c.PeerURI != "" {
					peers = append(peers, c.PeerURI)
				}
				if c.IsHandheld() {
					allowedPeers = append(allowedPeers, c.PublicKey)
				}
			}
			meshNode, err = mesh.NewNode(mesh.NodeConfig{
				Identity:           id,
				ProfileName:        cfg.ProfileName,
				ProfileAvatar:      cfg.ProfileAvatar,
				ListenAddrs:        []string{"tcp://0.0.0.0:0"},
				Peers:              peers,
				EnableMulticast:    cfg.EnableMulticast,
				EnableLANDiscovery: true,
				BroadcastLANName:   cfg.BroadcastLANName,
				GroupChatEnabled:   cfg.GroupChatEnabled,
				GroupMembers:       cfg.GroupMembers,
				AllowedPeers:       allowedPeers,
				WebSetupPort:       cfg.WebSetupPort,
				NetplayTargetAddr:  fmt.Sprintf("127.0.0.1:%d", cfg.NetplayPort),
				InboxDir:           store.InboxDir(),
				OnVoiceReceived:    application.OnMeshVoice,
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "[mesh] yggdrasil disabled: %v\n", err)
			} else {
				defer meshNode.Close()
				application.SetMesh(meshNode)
			}
		}

		webSrv, err = websetup.NewServer(websetup.Options{
			ListenAddr:   fmt.Sprintf(":%d", cfg.WebSetupPort),
			ConfigPath:   *cfgPath,
			ContactsPath: *contactsPath,
			Config:       cfg,
			Contacts:     contacts,
			Mesh:         meshNode,
			OnUpdated:    application.UpdateConfig,
		})
		if err == nil {
			application.SetSetupServer(webSrv, 10*time.Minute)
			defer webSrv.Close()
		}
	}

	if *setupModeFlag || (!*mockMode && !config.IsConfigured(cfg, contacts)) {
		application.SetSetupMode(true)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if runner, ok := backend.(display.MainLoopRunner); ok {
		var runErr error
		runner.RunMainLoop(func() {
			runErr = application.Run(ctx)
		})
		if runErr != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", runErr)
			os.Exit(1)
		}
		return
	}

	if err := application.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
}

func runTestTelegram(cfgPath, contactsPath string) error {
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	if cfg.BotToken == "" || cfg.BotToken == "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN" {
		return fmt.Errorf("bot_token is not configured in %s", cfgPath)
	}
	contacts, err := config.LoadContactsOptional(contactsPath)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client := relay.NewClient(cfg.BotToken)
	me, err := client.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("getMe: %w", err)
	}

	fmt.Printf("Telegram Bot OK: @%s (id=%d, name=%q)\n", me.Username, me.ID, me.FirstName)
	fmt.Printf("Allowed contacts (%d):\n", len(contacts))
	for _, c := range contacts {
		fmt.Printf("  - %s (chat_id=%d, handheld=%v)\n", c.Name, c.ChatID, c.IsHandheld())
	}
	return nil
}

func runSplash(path string, durSec int, rotate string) error {
	img, err := display.LoadSplashRGBA(path, ui.ScreenWidth, ui.ScreenHeight)
	if err != nil {
		return err
	}
	backend, err := display.OpenBackend(rotate, false, false, false)
	if err != nil {
		return err
	}
	defer backend.Close()

	if runner, ok := backend.(display.MainLoopRunner); ok {
		runner.RunMainLoop(func() {
			_ = backend.Present(img)
			time.Sleep(time.Duration(durSec) * time.Second)
		})
		return nil
	}

	if err := backend.Present(img); err != nil {
		return err
	}
	time.Sleep(time.Duration(durSec) * time.Second)
	return nil
}

func writePreviewPNG(outPath, bgDir, bgFile, previewState string, w, h int) error {
	bg := ui.LoadRandomSplashBackgroundForSize(bgDir, bgFile, w, h)
	contacts := config.MockContacts()
	views := make([]ui.ContactView, len(contacts))
	for i, c := range contacts {
		pres := ""
		if c.IsHandheld() {
			pres = string(mesh.PresenceLAN)
		}
		views[i] = ui.ContactView{
			Name:       c.Name,
			ChatID:     c.ChatID,
			PublicKey:  c.PublicKey,
			IsHandheld: c.IsHandheld(),
			Presence:   pres,
			Avatar:     ui.LoadOrGenerateAvatar(c.Name, c.AvatarPath, ui.AvatarSize),
			Unread:     map[int]int{0: 2, 2: 1}[i],
			HasMessage: i%2 == 0,
		}
	}

	st := ui.ViewState{
		Width:       w,
		Height:      h,
		Background:  bg,
		Contacts:    views,
		Selected:    2,
		WiFiOnline:  true,
		QueuedCount: 0,
		MockMode:    false,
	}

	switch previewState {
	case "talking":
		eq := audio.NewEqualizer()
		for step := 0; step <= 40; step++ {
			eq.ProcessPCM(audio.SynthesizeMockSpeechFrame(step))
		}
		bands, peaks := eq.Snapshot(ui.WaveformBars)
		st.Selected = 0
		st.Recording = true
		st.RecLevel = eq.Level()
		st.RecWaveform = bands
		st.RecPeaks = peaks
		st.RecElapsed = 3 * time.Second
	case "playing":
		st.Selected = 0
		st.Playing = true
		st.PlayProgress = 0.62
	case "netplay":
		st.NetplayActive = true
		st.NetplayPeer = "Alex"
		st.NetplayAddr = "127.0.0.1:55435"
	case "setup":
		qr, _ := ui.EncodeQR("http://192.168.1.42:8080")
		st.SetupMode = true
		st.SetupURL = "http://192.168.1.42:8080"
		st.SetupPIN = "4821"
		st.SetupIPv6 = "201:7f12:abcd:4321:90ef:1122:3344:5566"
		st.SetupHasContacts = true
		st.SetupQR = qr
	}

	frame := ui.RenderFrame(st)
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, frame)
}

func runSelfTest(previewPath, bgDir, bgFile, previewState string, w, h int) error {
	if w <= 0 || h <= 0 {
		w, h = ui.ScreenWidth, ui.ScreenHeight
	}
	tmpDir, err := os.MkdirTemp("", "questcall-selftest-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	for _, r := range []rune{'Å', 'Ä', 'Ö', 'å', 'ä', 'ö'} {
		if !ui.HasGlyph(r) {
			return fmt.Errorf("missing Swedish glyph %q", r)
		}
	}

	if _, err := ui.EncodeQR("http://192.168.1.42:8080"); err != nil {
		return fmt.Errorf("qr encode: %w", err)
	}

	store, err := relay.Open(tmpDir)
	if err != nil {
		return fmt.Errorf("relay.Open: %w", err)
	}
	contacts := config.MockContacts()

	for _, sz := range [][2]int{{1280, 720}, {640, 480}} {
		backend := display.NewHeadlessBackend()
		backend.Width, backend.Height = sz[0], sz[1]

		cfg := config.DefaultConfig()
		cfg.DataDir = tmpDir
		cfg.BgDir = bgDir
		cfg.BgFile = bgFile
		cfg.RecordMinMs = 1

		application := app.New(cfg, contacts, store, nil, backend, true)
		application.HandleEvent(display.Event{Kind: display.EventRight})
		application.HandleEvent(display.Event{Kind: display.EventMockIncoming})
		application.HandleEvent(display.Event{Kind: display.EventTalkDown})
		time.Sleep(50 * time.Millisecond)
		application.HandleEvent(display.Event{Kind: display.EventTalkUp})

		frame := ui.RenderFrame(application.BuildViewState())
		if frame.Bounds() != image.Rect(0, 0, sz[0], sz[1]) {
			_ = backend.Close()
			return fmt.Errorf("unexpected frame bounds at %dx%d: %v", sz[0], sz[1], frame.Bounds())
		}
		if err := backend.Present(frame); err != nil {
			_ = backend.Close()
			return err
		}
		_ = backend.Close()
	}

	if previewPath != "" {
		if err := writePreviewPNG(previewPath, bgDir, bgFile, previewState, w, h); err != nil {
			return err
		}
	}
	return nil
}
