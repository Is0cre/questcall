package relay

import (
	"context"
	"errors"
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
