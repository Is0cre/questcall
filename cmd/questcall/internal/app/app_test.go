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
