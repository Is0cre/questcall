package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/display"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
)

func TestAppContactsNavigationRecordAndPlayback(t *testing.T) {
	dir := t.TempDir()
	st, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DataDir = dir
	cfg.RecordMinMs = 5

	contacts := config.MockContacts()
	be := display.NewHeadlessBackend()
	be.Width, be.Height = 640, 480
	defer be.Close()

	a := New(cfg, contacts, st, nil, be, true)

	// Setup toggle via Select
	a.HandleEvent(display.Event{Kind: display.EventSetup})
	if stView := a.BuildViewState(); !stView.SetupMode || stView.SetupQR == nil || stView.Width != 640 {
		t.Fatalf("expected SetupMode=true with QR at 640x480, got %+v", stView.SetupMode)
	}
	a.HandleEvent(display.Event{Kind: display.EventSetup})

	// Wrap left from 0 -> last, then right -> 0
	a.HandleEvent(display.Event{Kind: display.EventLeft})
	if stView := a.BuildViewState(); stView.Selected != len(contacts)-1 {
		t.Fatalf("Selected after Left = %d, want %d", stView.Selected, len(contacts)-1)
	}
	a.HandleEvent(display.Event{Kind: display.EventRight})
	if stView := a.BuildViewState(); stView.Selected != 0 {
		t.Fatalf("Selected after Right = %d, want 0", stView.Selected)
	}

	// Netplay toggle on handheld contact (Alex at index 2)
	a.HandleEvent(display.Event{Kind: display.EventRight})
	a.HandleEvent(display.Event{Kind: display.EventRight})
	a.HandleEvent(display.Event{Kind: display.EventPlayTogether})
	if !a.BuildViewState().NetplayActive {
		t.Fatal("expected NetplayActive=true after EventPlayTogether on handheld contact")
	}
	a.HandleEvent(display.Event{Kind: display.EventPlayTogether})
	if a.BuildViewState().NetplayActive {
		t.Fatal("expected NetplayActive=false on second EventPlayTogether")
	}

	// Select back to Daddy (0), Hold A to record, release A to enqueue
	a.HandleEvent(display.Event{Kind: display.EventLeft})
	a.HandleEvent(display.Event{Kind: display.EventLeft})
	a.HandleEvent(display.Event{Kind: display.EventTalkDown})
	if !a.BuildViewState().Recording {
		t.Fatal("expected Recording=true after EventTalkDown")
	}
	time.Sleep(25 * time.Millisecond)
	a.HandleEvent(display.Event{Kind: display.EventTalkUp})
	if a.BuildViewState().Recording {
		t.Fatal("expected Recording=false after EventTalkUp")
	}
	if st.PendingCount() != 1 {
		t.Fatalf("PendingCount = %d, want 1", st.PendingCount())
	}

	// Simulate incoming voice message and verify B clears unread
	inFile := filepath.Join(st.InboxDir(), "in.wav")
	if err := os.WriteFile(inFile, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.AddIncoming(relay.InboxMessage{
		MessageID:   1,
		ChatID:      100001,
		FilePath:    inFile,
		DurationSec: 1,
		Unread:      true,
	}); err != nil {
		t.Fatal(err)
	}
	if st.UnreadCount(100001) != 1 {
		t.Fatalf("UnreadCount = %d, want 1", st.UnreadCount(100001))
	}

	a.HandleEvent(display.Event{Kind: display.EventPlay})
	if st.UnreadCount(100001) != 0 {
		t.Fatalf("UnreadCount after EventPlay = %d, want 0", st.UnreadCount(100001))
	}
	a.HandleEvent(display.Event{Kind: display.EventPlay})
}

func TestP2PVoiceAndTelegramFallbackDelivery(t *testing.T) {
	// Telegram server for fallback verification
	tgCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/botTOK/sendVoice" {
			tgCalled = true
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":9}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	idA, _ := mesh.GenerateIdentity()
	idB, _ := mesh.GenerateIdentity()
	dir := t.TempDir()
	st, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	nodeA, err := mesh.NewNode(mesh.NodeConfig{Identity: idA, ListenAddrs: []string{"tcp://127.0.0.1:0"}, InboxDir: st.InboxDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer nodeA.Close()

	cl := relay.NewClient("TOK")
	cl.BaseURL = srv.URL

	be := display.NewHeadlessBackend()
	defer be.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = dir
	cfg.BotToken = "TOK"
	contacts := []config.Contact{
		{Name: "Mom", ChatID: 101},
		{Name: "Alex", PublicKey: idB.PublicKeyHex},
	}
	a := New(cfg, contacts, st, cl, be, false)
	a.SetMesh(nodeA)

	// Telegram delivery path
	clip := filepath.Join(st.OutboxDir(), "mom.wav")
	_ = os.WriteFile(clip, []byte("RIFF"), 0o644)
	if err := a.deliverOutboxItem(context.Background(), relay.OutboxItem{ID: "1", ChatID: 101, FilePath: clip, DurationSec: 2}); err != nil {
		t.Fatalf("Telegram deliverOutboxItem: %v", err)
	}
	if !tgCalled {
		t.Fatal("expected Telegram sendVoice fallback to be called")
	}

	// Incoming P2P voice attribution to Alex
	p2pClip := filepath.Join(st.InboxDir(), "from_alex.wav")
	_ = os.WriteFile(p2pClip, []byte("RIFF"), 0o644)
	a.OnMeshVoice(mesh.IncomingVoice{
		SenderPubHex: strings.ToLower(idB.PublicKeyHex),
		FilePath:     p2pClip,
		DurationSec:  3,
		ReceivedAt:   time.Now(),
	})
	if st.UnreadCount(contacts[1].QueueKey()) != 1 {
		t.Fatalf("expected unread P2P message for Alex, got %d", st.UnreadCount(contacts[1].QueueKey()))
	}
}

func TestAllowlistFiltersUnknownChatID(t *testing.T) {
	dir := t.TempDir()
	st, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DataDir = dir

	be := display.NewHeadlessBackend()
	defer be.Close()

	a := New(cfg, []config.Contact{{Name: "Daddy", ChatID: 101}}, st, nil, be, false)
	a.processUpdate(context.Background(), relay.Update{
		UpdateID: 1,
		Message: &relay.Message{
			MessageID: 55,
			Chat:      relay.Chat{ID: 999999},
			Voice:     &relay.Voice{FileID: "ignored", Duration: 2},
		},
	})

	if _, ok := st.Latest(999999); ok {
		t.Fatal("expected unknown chat_id 999999 to be ignored")
	}
}

func TestPollUpdateAllowlistAndAtomicInbox(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/botTOK/getFile":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"voice-101","file_path":"voice/in.ogg"}}`))
		case "/file/botTOK/voice/in.ogg":
			_, _ = w.Write([]byte("OGG-VOICE-DATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DataDir = dir

	cl := relay.NewClient("TOK")
	cl.BaseURL = srv.URL

	be := display.NewHeadlessBackend()
	defer be.Close()

	a := New(cfg, []config.Contact{{Name: "Daddy", ChatID: 101}}, st, cl, be, false)
	a.processUpdate(context.Background(), relay.Update{
		UpdateID: 50,
		Message: &relay.Message{
			MessageID: 88,
			Chat:      relay.Chat{ID: 101},
			Voice:     &relay.Voice{FileID: "voice-101", Duration: 4},
		},
	})
	_ = st.SetUpdateOffset(51)

	msg, ok := st.Latest(101)
	if !ok {
		t.Fatal("expected incoming message for allowed chat_id 101")
	}
	if st.UnreadCount(101) != 1 {
		t.Fatalf("UnreadCount = %d, want 1", st.UnreadCount(101))
	}
	data, err := os.ReadFile(msg.FilePath)
	if err != nil || string(data) != "OGG-VOICE-DATA" {
		t.Fatalf("downloaded voice = %q, err=%v", string(data), err)
	}

	reloaded, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.UpdateOffset() != 51 {
		t.Fatalf("UpdateOffset = %d, want 51", reloaded.UpdateOffset())
	}
}

type fakeSetupServer struct {
	running      bool
	lastActivity time.Time
	startCount   int
	closeCount   int
}

func (f *fakeSetupServer) Start() (string, error) {
	f.running = true
	f.startCount++
	f.lastActivity = time.Now()
	return "127.0.0.1:18080", nil
}

func (f *fakeSetupServer) Close() error {
	f.running = false
	f.closeCount++
	return nil
}

func (f *fakeSetupServer) IsRunning() bool {
	return f.running
}

func (f *fakeSetupServer) LastActivity() time.Time {
	return f.lastActivity
}

func TestSetupServerLifecycleAndIdleTimeout(t *testing.T) {
	dir := t.TempDir()
	st, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DataDir = dir

	be := display.NewHeadlessBackend()
	defer be.Close()

	a := New(cfg, config.MockContacts(), st, nil, be, true)
	srv := &fakeSetupServer{}
	a.SetSetupServer(srv, 50*time.Millisecond)

	if srv.IsRunning() || srv.startCount != 0 {
		t.Fatalf("expected setup server stopped initially, got running=%v starts=%d", srv.IsRunning(), srv.startCount)
	}

	// Entering Admin Setup starts the listener.
	a.SetSetupMode(true)
	if !srv.IsRunning() || srv.startCount != 1 {
		t.Fatalf("expected setup server running in setup mode, got running=%v starts=%d", srv.IsRunning(), srv.startCount)
	}

	// Exiting via SELECT button stops the listener.
	a.HandleEvent(display.Event{Kind: display.EventSetup})
	if srv.IsRunning() || srv.closeCount != 1 {
		t.Fatalf("expected setup server closed on exit, got running=%v closes=%d", srv.IsRunning(), srv.closeCount)
	}

	// Re-entering starts it again cleanly, then idle timeout shuts it down.
	a.HandleEvent(display.Event{Kind: display.EventSetup})
	if !srv.IsRunning() || srv.startCount != 2 {
		t.Fatalf("expected setup server restarted, got running=%v starts=%d", srv.IsRunning(), srv.startCount)
	}
	time.Sleep(70 * time.Millisecond)
	a.checkSetupIdleTimeout()
	if srv.IsRunning() || a.BuildViewState().SetupMode {
		t.Fatalf("expected setup server & mode to close on idle timeout, running=%v setupMode=%v", srv.IsRunning(), a.BuildViewState().SetupMode)
	}
}

func TestPerContactClipBrowsingAndNonInterruptingIncoming(t *testing.T) {
	dir := t.TempDir()
	st, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DataDir = dir

	contacts := config.MockContacts()
	c0Key := contacts[0].QueueKey()
	c1Key := contacts[1].QueueKey()

	for i := 1; i <= 3; i++ {
		if err := st.AddIncoming(relay.InboxMessage{
			MessageID:   int64(i),
			ChatID:      c0Key,
			Sender:      contacts[0].Name,
			FilePath:    filepath.Join(st.InboxDir(), "mock-c0.wav"),
			DurationSec: 2,
			ReceivedAt:  time.Now(),
			Unread:      true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 2; i++ {
		if err := st.AddIncoming(relay.InboxMessage{
			MessageID:   int64(100 + i),
			ChatID:      c1Key,
			Sender:      contacts[1].Name,
			FilePath:    filepath.Join(st.InboxDir(), "mock-c1.wav"),
			DurationSec: 2,
			ReceivedAt:  time.Now(),
			Unread:      true,
		}); err != nil {
			t.Fatal(err)
		}
	}

	be := display.NewHeadlessBackend()
	defer be.Close()

	a := New(cfg, contacts, st, nil, be, true)
	vs := a.BuildViewState()
	if vs.Contacts[0].ClipIndex != 1 || vs.Contacts[0].ClipTotal != 3 || vs.Contacts[0].Unread != 3 {
		t.Fatalf("initial c0 clip view = %+v, want 1/3 unread=3", vs.Contacts[0])
	}

	// Step forward/back across cached clips with LB / RB.
	a.HandleEvent(display.Event{Kind: display.EventClipNext})
	if got := a.BuildViewState().Contacts[0].ClipIndex; got != 2 {
		t.Fatalf("after ClipNext ClipIndex = %d, want 2", got)
	}
	a.HandleEvent(display.Event{Kind: display.EventClipNext})
	if got := a.BuildViewState().Contacts[0].ClipIndex; got != 3 {
		t.Fatalf("after second ClipNext ClipIndex = %d, want 3", got)
	}
	a.HandleEvent(display.Event{Kind: display.EventClipPrev})
	if got := a.BuildViewState().Contacts[0].ClipIndex; got != 2 {
		t.Fatalf("after ClipPrev ClipIndex = %d, want 2", got)
	}

	// Play selected clip 2/3 -> clears unread only for that clip and keeps playing.
	a.HandleEvent(display.Event{Kind: display.EventPlay})
	vsPlaying := a.BuildViewState()
	if !vsPlaying.Playing || vsPlaying.Contacts[0].Unread != 2 {
		t.Fatalf("expected active playback with 2 unread remaining, got playing=%v unread=%d", vsPlaying.Playing, vsPlaying.Contacts[0].Unread)
	}

	// Delivering a new incoming clip must NOT interrupt active playback.
	_ = st.AddIncoming(relay.InboxMessage{
		MessageID:   4,
		ChatID:      c0Key,
		Sender:      contacts[0].Name,
		FilePath:    filepath.Join(st.InboxDir(), "mock-c0-4.wav"),
		DurationSec: 2,
		ReceivedAt:  time.Now(),
		Unread:      true,
	})
	vsAfterIncoming := a.BuildViewState()
	if !vsAfterIncoming.Playing || vsAfterIncoming.Contacts[0].ClipTotal != 4 || vsAfterIncoming.Contacts[0].Unread != 3 {
		t.Fatalf("incoming clip disrupted playback or counts: playing=%v c0=%+v", vsAfterIncoming.Playing, vsAfterIncoming.Contacts[0])
	}

	// Switching contact stops playback and shows Contact 1's isolated 1/2 cache.
	a.HandleEvent(display.Event{Kind: display.EventRight})
	vsC1 := a.BuildViewState()
	if vsC1.Selected != 1 || vsC1.Playing || vsC1.Contacts[1].ClipIndex != 1 || vsC1.Contacts[1].ClipTotal != 2 {
		t.Fatalf("unexpected c1 state after switch: sel=%d playing=%v c1=%+v", vsC1.Selected, vsC1.Playing, vsC1.Contacts[1])
	}
}

func TestGroupChannelBoundedCacheFanoutAndRejection(t *testing.T) {
	dir := t.TempDir()
	st, err := relay.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	leoKey := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	samKey := "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	rogueKey := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	contacts := []config.Contact{
		{Name: "Mom", ChatID: 100001, AvatarPath: "preset:fox"},
		{Name: "Leo", PublicKey: leoKey, AvatarPath: "preset:robot"},
		{Name: "Sam", PublicKey: samKey, AvatarPath: "preset:knight"},
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = dir
	cfg.RecordMinMs = 5
	cfg.GroupChatEnabled = false
	cfg.GroupMembers = []string{leoKey, samKey}

	be := display.NewHeadlessBackend()
	defer be.Close()
	a := New(cfg, contacts, st, nil, be, true)

	// 1. Default group_chat_enabled=false: GROUP channel is hidden and incoming group clip is rejected + removed.
	if vs := a.BuildViewState(); len(vs.Contacts) != 3 {
		t.Fatalf("expected 3 channels when group disabled, got %d", len(vs.Contacts))
	}
	rejectedFile := filepath.Join(st.InboxDir(), "rejected.wav")
	_ = os.WriteFile(rejectedFile, []byte("NOPE"), 0o600)
	a.OnMeshVoice(mesh.IncomingVoice{
		SenderPubHex: leoKey,
		FilePath:     rejectedFile,
		DurationSec:  2,
		ReceivedAt:   time.Now(),
		IsGroup:      true,
	})
	if len(st.Clips(config.GroupQueueKey)) != 0 {
		t.Fatal("expected group clip to be rejected when group_chat_enabled=false")
	}
	if _, err := os.Stat(rejectedFile); !os.IsNotExist(err) {
		t.Fatal("expected rejected group clip file to be removed")
	}

	// 2. Enable GroupChatEnabled: GROUP channel appears with member count 2.
	cfg.GroupChatEnabled = true
	a.UpdateConfig(cfg, contacts)
	vs := a.BuildViewState()
	if len(vs.Contacts) != 4 {
		t.Fatalf("expected 4 channels with GROUP enabled, got %d", len(vs.Contacts))
	}
	grpView := vs.Contacts[3]
	if !grpView.IsGroup || grpView.GroupCount != 2 || grpView.Name != "GROUP" || grpView.ChatID != config.GroupQueueKey {
		t.Fatalf("unexpected GROUP channel view: %+v", grpView)
	}

	// 3. Paired non-member (Mom or rogueKey) sending IsGroup=true is strictly rejected.
	rogueFile := filepath.Join(st.InboxDir(), "rogue.wav")
	_ = os.WriteFile(rogueFile, []byte("ROGUE"), 0o600)
	a.OnMeshVoice(mesh.IncomingVoice{
		SenderPubHex: rogueKey,
		FilePath:     rogueFile,
		DurationSec:  2,
		ReceivedAt:   time.Now(),
		IsGroup:      true,
	})
	if len(st.Clips(config.GroupQueueKey)) != 0 {
		t.Fatal("expected unpaired sender group clip to be rejected")
	}

	// 4. Deliver 12 group clips from Leo and Sam -> bounded at 10, oldest 2 deleted, sender preserved.
	var createdFiles []string
	for i := 0; i < 12; i++ {
		sender := leoKey
		if i%2 == 1 {
			sender = samKey
		}
		p := filepath.Join(st.InboxDir(), time.Now().Format("150405.000000000")+".wav")
		_ = os.WriteFile(p, []byte("WAVE"), 0o600)
		createdFiles = append(createdFiles, p)
		a.OnMeshVoice(mesh.IncomingVoice{
			SenderPubHex: sender,
			FilePath:     p,
			DurationSec:  2,
			ReceivedAt:   time.Now().Add(time.Duration(i) * time.Millisecond),
			IsGroup:      true,
		})
		time.Sleep(time.Millisecond)
	}
	grpClips := st.Clips(config.GroupQueueKey)
	if len(grpClips) != relay.DefaultMaxClipsPerContact {
		t.Fatalf("expected %d bounded group clips, got %d", relay.DefaultMaxClipsPerContact, len(grpClips))
	}
	if _, err := os.Stat(createdFiles[0]); !os.IsNotExist(err) {
		t.Fatal("expected oldest evicted group clip file[0] to be deleted")
	}
	if _, err := os.Stat(createdFiles[11]); err != nil {
		t.Fatalf("expected newest group clip file[11] to exist: %v", err)
	}

	// Navigate to GROUP (index 3) and browse with LB/RB, checking ClipSender and non-interrupting playback.
	a.HandleEvent(display.Event{Kind: display.EventRight}) // 1
	a.HandleEvent(display.Event{Kind: display.EventRight}) // 2
	a.HandleEvent(display.Event{Kind: display.EventRight}) // 3 (GROUP)
	vsGrp := a.BuildViewState()
	if vsGrp.Selected != 3 || vsGrp.Contacts[3].ClipIndex != 1 || vsGrp.Contacts[3].ClipTotal != 10 || vsGrp.Contacts[3].ClipSender != "Sam" {
		t.Fatalf("unexpected GROUP state before browse: sel=%d view=%+v", vsGrp.Selected, vsGrp.Contacts[3])
	}
	a.HandleEvent(display.Event{Kind: display.EventClipNext})
	vsNext := a.BuildViewState()
	if vsNext.Contacts[3].ClipIndex != 2 || vsNext.Contacts[3].ClipSender != "Leo" {
		t.Fatalf("after ClipNext expected 2/10 Leo, got %+v", vsNext.Contacts[3])
	}

	a.HandleEvent(display.Event{Kind: display.EventPlay})
	if !a.BuildViewState().Playing {
		t.Fatal("expected group clip playback to start")
	}
	pExtra := filepath.Join(st.InboxDir(), "extra-group.wav")
	_ = os.WriteFile(pExtra, []byte("WAVE"), 0o600)
	a.OnMeshVoice(mesh.IncomingVoice{
		SenderPubHex: leoKey,
		FilePath:     pExtra,
		DurationSec:  2,
		ReceivedAt:   time.Now(),
		IsGroup:      true,
	})
	if !a.BuildViewState().Playing {
		t.Fatal("expected new incoming group voice not to interrupt active playback")
	}
	a.HandleEvent(display.Event{Kind: display.EventPlay}) // stop playback

	// 5. Hold A on GROUP -> stages 2 independent IsGroup outbox items targeting leoKey and samKey (no Telegram fallback).
	a.HandleEvent(display.Event{Kind: display.EventTalkDown})
	time.Sleep(40 * time.Millisecond)
	a.HandleEvent(display.Event{Kind: display.EventTalkUp})

	outbox := st.SnapshotOutbox()
	if len(outbox) != 2 {
		t.Fatalf("expected 2 fanned-out group outbox items, got %d", len(outbox))
	}
	seenPeers := map[string]bool{}
	for _, it := range outbox {
		if !it.IsGroup || it.ChatID != config.GroupQueueKey {
			t.Fatalf("unexpected group outbox item: %+v", it)
		}
		if _, err := os.Stat(it.FilePath); err != nil {
			t.Fatalf("staged group outbox file missing %q: %v", it.FilePath, err)
		}
		seenPeers[it.PeerKey] = true
	}
	if !seenPeers[leoKey] || !seenPeers[samKey] {
		t.Fatalf("expected outbox items for both leoKey and samKey, got %v", seenPeers)
	}

	// Verify deliverOutboxItem rejects IsGroup items without mesh and never falls back to Telegram even if ChatID > 0.
	tgHits := 0
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tgHits++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgSrv.Close()
	a.mu.Lock()
	a.tg = &relay.Client{Token: "TEST", BaseURL: tgSrv.URL, HTTPClient: tgSrv.Client()}
	a.mu.Unlock()
	err = a.deliverOutboxItem(context.Background(), relay.OutboxItem{
		ID:       "grp-no-mesh",
		ChatID:   100001,
		PeerKey:  leoKey,
		IsGroup:  true,
		FilePath: outbox[0].FilePath,
	})
	if err == nil || tgHits != 0 {
		t.Fatalf("expected error without Telegram fallback for group item, err=%v tgHits=%d", err, tgHits)
	}
}
