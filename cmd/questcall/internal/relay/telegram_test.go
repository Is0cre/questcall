package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTelegramClientMethods(t *testing.T) {
	var gotChatID, gotDuration, gotVoiceBody string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/botTESTTOKEN/getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":777,"is_bot":true,"first_name":"QuestCall","username":"questcall_bot"}}`))

		case "/botTESTTOKEN/sendVoice":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Fatalf("ParseMultipartForm: %v", err)
			}
			gotChatID = r.FormValue("chat_id")
			gotDuration = r.FormValue("duration")
			f, _, err := r.FormFile("voice")
			if err != nil {
				t.Fatalf("FormFile: %v", err)
			}
			b, _ := io.ReadAll(f)
			f.Close()
			gotVoiceBody = string(b)
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))

		case "/botTESTTOKEN/getUpdates":
			_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":99,"message":{"message_id":7,"date":1700000000,"chat":{"id":42},"voice":{"file_id":"fid1","duration":5}}}]}`))

		case "/botTESTTOKEN/getFile":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"fid1","file_path":"voice/msg.ogg"}}`))

		case "/file/botTESTTOKEN/voice/msg.ogg":
			_, _ = w.Write([]byte("OGG-PAYLOAD"))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := NewClient("TESTTOKEN")
	cl.BaseURL = srv.URL

	tmp := t.TempDir()
	voiceFile := filepath.Join(tmp, "out.ogg")
	if err := os.WriteFile(voiceFile, []byte("VOICE-BYTES"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	me, err := cl.GetMe(ctx)
	if err != nil {
		t.Fatalf("GetMe: %v", err)
	}
	if me.ID != 777 || me.Username != "questcall_bot" {
		t.Fatalf("unexpected GetMe: %+v", me)
	}
	if err := cl.SendVoice(ctx, 42, voiceFile, 3); err != nil {
		t.Fatalf("SendVoice: %v", err)
	}
	if gotChatID != "42" || gotDuration != "3" || gotVoiceBody != "VOICE-BYTES" {
		t.Fatalf("unexpected sendVoice payload: chat=%q dur=%q body=%q", gotChatID, gotDuration, gotVoiceBody)
	}

	updates, err := cl.GetUpdates(ctx, 0, 1)
	if err != nil {
		t.Fatalf("GetUpdates: %v", err)
	}
	if len(updates) != 1 || updates[0].UpdateID != 99 || updates[0].Message.Voice.FileID != "fid1" {
		t.Fatalf("unexpected updates: %+v", updates)
	}

	dlDest := filepath.Join(tmp, "dl.ogg")
	if err := cl.DownloadFile(ctx, "fid1", dlDest); err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	got, err := os.ReadFile(dlDest)
	if err != nil || !strings.EqualFold(string(got), "OGG-PAYLOAD") {
		t.Fatalf("downloaded = %q, err=%v", string(got), err)
	}
}

func TestDiscoverChat(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botTOK/getUpdates" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":105,"message":{"message_id":9,"from":{"id":555123,"first_name":"Mom","username":"mom_user"},"chat":{"id":555123,"first_name":"Mom","username":"mom_user"},"text":"/start"}}]}`))
	}))
	defer srv.Close()

	cl := NewClient("TOK")
	cl.BaseURL = srv.URL

	discovered, nextOffset, err := cl.DiscoverChat(context.Background(), 0, 3*time.Second)
	if err != nil {
		t.Fatalf("DiscoverChat: %v", err)
	}
	if discovered.ChatID != 555123 || discovered.Name != "Mom" || discovered.Username != "mom_user" {
		t.Fatalf("unexpected discovered chat: %+v", discovered)
	}
	if nextOffset != 106 {
		t.Fatalf("nextOffset = %d, want 106", nextOffset)
	}
}
