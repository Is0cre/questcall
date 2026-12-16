package relay

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOutboxPersistenceAndMarkSent(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	clip := filepath.Join(st.OutboxDir(), "voice1.ogg")
	if err := os.WriteFile(clip, []byte("fake-ogg"), 0o644); err != nil {
		t.Fatal(err)
	}

	item, err := st.Enqueue(12345, clip, 4)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if st.PendingCount() != 1 {
		t.Fatalf("PendingCount = %d, want 1", st.PendingCount())
	}

	reloaded, err := Open(dir)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	if reloaded.PendingCount() != 1 {
		t.Fatalf("reloaded PendingCount = %d, want 1", reloaded.PendingCount())
	}

	if err := reloaded.RecordAttempt(item.ID, "network down"); err != nil {
		t.Fatalf("RecordAttempt: %v", err)
	}
	items := reloaded.SnapshotOutbox()
	if items[0].Attempts != 1 || items[0].LastError != "network down" {
		t.Fatalf("unexpected retry metadata: %+v", items[0])
	}

	if err := reloaded.MarkSent(item.ID); err != nil {
		t.Fatalf("MarkSent: %v", err)
	}
	if reloaded.PendingCount() != 0 {
		t.Fatalf("PendingCount after MarkSent = %d, want 0", reloaded.PendingCount())
	}
	if _, err := os.Stat(clip); !os.IsNotExist(err) {
		t.Fatalf("expected clip to be deleted after MarkSent")
	}
}

func TestRunWorkerRetriesAndDelivers(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	clip := filepath.Join(st.OutboxDir(), "clip.ogg")
	if err := os.WriteFile(clip, []byte("ogg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnqueueForContact(99, "abcd", clip, 2); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	trigger := make(chan struct{}, 2)
	sentCh := make(chan OutboxItem, 1)
	attempts := 0

	go st.RunWorker(ctx, func(ctx context.Context, item OutboxItem) error {
		attempts++
		if attempts == 1 {
			return errors.New("offline")
		}
		return nil
	}, trigger, func(item OutboxItem) {
		sentCh <- item
		cancel()
	}, func(item OutboxItem, err error) {
		trigger <- struct{}{}
	})

	select {
	case got := <-sentCh:
		if got.PeerKey != "abcd" {
			t.Fatalf("PeerKey = %q, want abcd", got.PeerKey)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for retry delivery")
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if st.PendingCount() != 0 {
		t.Fatalf("PendingCount = %d, want 0", st.PendingCount())
	}
}

func TestInboxAndOffsetPersistence(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.AddIncoming(InboxMessage{
		MessageID:   10,
		ChatID:      555,
		FilePath:    filepath.Join(st.InboxDir(), "in1.ogg"),
		DurationSec: 3,
		ReceivedAt:  time.Now(),
		Unread:      true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetUpdateOffset(42); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.UnreadCount(555) != 1 {
		t.Fatalf("UnreadCount = %d, want 1", reloaded.UnreadCount(555))
	}
	if reloaded.UpdateOffset() != 42 {
		t.Fatalf("UpdateOffset = %d, want 42", reloaded.UpdateOffset())
	}
	latest, ok := reloaded.Latest(555)
	if !ok || latest.MessageID != 10 {
		t.Fatalf("Latest = %+v, ok=%v", latest, ok)
	}
	if err := reloaded.MarkRead(555); err != nil {
		t.Fatal(err)
	}
	if reloaded.UnreadCount(555) != 0 {
		t.Fatalf("UnreadCount after MarkRead = %d, want 0", reloaded.UnreadCount(555))
	}
}

func TestPerContactBoundedVoiceCacheFIFOAndCleanup(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.MaxClipsPerContact() != DefaultMaxClipsPerContact {
		t.Fatalf("MaxClipsPerContact = %d, want %d", st.MaxClipsPerContact(), DefaultMaxClipsPerContact)
	}

	const contactA int64 = 1001
	const contactB int64 = 2002

	filesA := make([]string, 13)
	for i := 1; i <= 13; i++ {
		p := filepath.Join(st.InboxDir(), fmt.Sprintf("a-%02d.wav", i))
		if err := os.WriteFile(p, []byte("audio-a"), 0o600); err != nil {
			t.Fatal(err)
		}
		filesA[i-1] = p
		if err := st.AddIncoming(InboxMessage{
			MessageID:   int64(i),
			ChatID:      contactA,
			Sender:      "Mom",
			FilePath:    p,
			DurationSec: 2,
			ReceivedAt:  time.Now().Add(time.Duration(i) * time.Second),
			Unread:      true,
		}); err != nil {
			t.Fatalf("AddIncoming A %d: %v", i, err)
		}
	}

	filesB := make([]string, 4)
	for i := 1; i <= 4; i++ {
		p := filepath.Join(st.InboxDir(), fmt.Sprintf("b-%02d.wav", i))
		if err := os.WriteFile(p, []byte("audio-b"), 0o600); err != nil {
			t.Fatal(err)
		}
		filesB[i-1] = p
		if err := st.AddIncoming(InboxMessage{
			MessageID:   int64(100 + i),
			ChatID:      contactB,
			Sender:      "Leo",
			FilePath:    p,
			DurationSec: 3,
			ReceivedAt:  time.Now().Add(time.Duration(i) * time.Second),
			Unread:      true,
		}); err != nil {
			t.Fatalf("AddIncoming B %d: %v", i, err)
		}
	}

	// Contact A keeps only clips 13..4 (newest-first); clips 1..3 evicted & deleted.
	clipsA := st.Clips(contactA)
	if len(clipsA) != 10 || st.ClipCount(contactA) != 10 {
		t.Fatalf("contactA len = %d (%d), want 10", len(clipsA), st.ClipCount(contactA))
	}
	if clipsA[0].MessageID != 13 || clipsA[9].MessageID != 4 {
		t.Fatalf("unexpected newest/oldest MessageIDs for contactA: newest=%d oldest=%d", clipsA[0].MessageID, clipsA[9].MessageID)
	}
	for i := 0; i < 3; i++ {
		if _, err := os.Stat(filesA[i]); !os.IsNotExist(err) {
			t.Fatalf("expected evicted clip %s to be deleted, stat err=%v", filesA[i], err)
		}
	}
	for i := 3; i < 13; i++ {
		if _, err := os.Stat(filesA[i]); err != nil {
			t.Fatalf("expected retained clip %s to exist: %v", filesA[i], err)
		}
	}

	// Contact B stays completely isolated with all 4 clips intact on disk.
	clipsB := st.Clips(contactB)
	if len(clipsB) != 4 || st.UnreadCount(contactB) != 4 {
		t.Fatalf("contactB clips=%d unread=%d, want 4/4", len(clipsB), st.UnreadCount(contactB))
	}
	for _, p := range filesB {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected contactB clip %s untouched: %v", p, err)
		}
	}

	// Marking one clip read leaves other unread clips intact and persists on reload.
	if err := st.MarkMessageRead(contactA, 13); err != nil {
		t.Fatal(err)
	}
	if st.UnreadCount(contactA) != 9 {
		t.Fatalf("contactA UnreadCount after single read = %d, want 9", st.UnreadCount(contactA))
	}
	reloaded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rA := reloaded.Clips(contactA)
	if len(rA) != 10 || !rA[0].Played() || !rA[1].Unread {
		t.Fatalf("unexpected reloaded clip states: first=%+v second=%+v", rA[0], rA[1])
	}
}

func TestOldestUnreadFIFOOrder(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	const chatID int64 = 777
	if _, ok := st.OldestUnread(chatID); ok {
		t.Fatal("expected OldestUnread on empty chat to return false")
	}

	for _, id := range []int64{10, 20, 30} {
		if err := st.AddIncoming(InboxMessage{
			MessageID:   id,
			ChatID:      chatID,
			Sender:      "Mom",
			FilePath:    filepath.Join(st.InboxDir(), fmt.Sprintf("%d.wav", id)),
			DurationSec: 2,
			ReceivedAt:  time.Now(),
			Unread:      true,
		}); err != nil {
			t.Fatalf("AddIncoming %d: %v", id, err)
		}
	}

	if !st.HasMessage(chatID, 20) || st.HasMessage(chatID, 99) || st.HasMessage(chatID, 0) {
		t.Fatal("unexpected HasMessage result")
	}

	for _, wantID := range []int64{10, 20, 30} {
		got, ok := st.OldestUnread(chatID)
		if !ok || got.MessageID != wantID {
			t.Fatalf("OldestUnread = (%d, %v), want (%d, true)", got.MessageID, ok, wantID)
		}
		if err := st.MarkMessageRead(chatID, wantID); err != nil {
			t.Fatalf("MarkMessageRead %d: %v", wantID, err)
		}
	}

	if got, ok := st.OldestUnread(chatID); ok {
		t.Fatalf("expected no remaining unread clips, got %+v", got)
	}
}
