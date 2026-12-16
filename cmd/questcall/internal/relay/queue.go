package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// OutboxItem represents a recorded voice clip queued for Telegram or P2P mesh delivery.
type OutboxItem struct {
	ID          string    `json:"id"`
	ChatID      int64     `json:"chat_id"`
	PeerKey     string    `json:"peer_key,omitempty"`
	IsGroup     bool      `json:"is_group,omitempty"`
	FilePath    string    `json:"file_path"`
	DurationSec int       `json:"duration_sec"`
	CreatedAt   time.Time `json:"created_at"`
	Attempts    int       `json:"attempts"`
	LastError   string    `json:"last_error,omitempty"`
}

// DefaultMaxClipsPerContact is the default per-contact cap on cached received voice clips.
const DefaultMaxClipsPerContact = 10

// InboxMessage represents a received incoming voice clip from a contact.
type InboxMessage struct {
	MessageID   int64     `json:"message_id"`
	ChatID      int64     `json:"chat_id"`
	PeerKey     string    `json:"peer_key,omitempty"`
	Sender      string    `json:"sender,omitempty"`
	FilePath    string    `json:"file_path"`
	DurationSec int       `json:"duration_sec"`
	ReceivedAt  time.Time `json:"received_at"`
	Unread      bool      `json:"unread"`
}

// Played reports whether this cached voice clip has already been played.
func (m InboxMessage) Played() bool {
	return !m.Unread
}

type offsetState struct {
	UpdateOffset int64 `json:"update_offset"`
}

// SenderFn delivers a queued voice item over P2P mesh or Telegram relay.
type SenderFn func(ctx context.Context, item OutboxItem) error

// Store manages crash-safe outbox, inbox, and update offset persistence.
type Store struct {
	mu                 sync.Mutex
	rootDir            string
	outboxDir          string
	inboxDir           string
	outboxPath         string
	inboxPath          string
	offsetPath         string
	outbox             []OutboxItem
	inbox              map[int64][]InboxMessage
	maxClipsPerContact int
	updateOffset       int64
}

// Open initializes or reloads the persistent queue state under rootDir.
func Open(rootDir string) (*Store, error) {
	s := &Store{
		rootDir:            rootDir,
		outboxDir:          filepath.Join(rootDir, "outbox"),
		inboxDir:           filepath.Join(rootDir, "inbox"),
		outboxPath:         filepath.Join(rootDir, "outbox.json"),
		inboxPath:          filepath.Join(rootDir, "inbox.json"),
		offsetPath:         filepath.Join(rootDir, "update_offset.json"),
		inbox:              make(map[int64][]InboxMessage),
		maxClipsPerContact: DefaultMaxClipsPerContact,
	}
	for _, dir := range []string{s.rootDir, s.outboxDir, s.inboxDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// OutboxDir returns the directory where outgoing voice recordings should be stored.
func (s *Store) OutboxDir() string {
	return s.outboxDir
}

// InboxDir returns the directory where incoming voice notes are stored.
func (s *Store) InboxDir() string {
	return s.inboxDir
}

func (s *Store) load() error {
	if data, err := os.ReadFile(s.outboxPath); err == nil {
		if err := json.Unmarshal(data, &s.outbox); err != nil {
			return fmt.Errorf("parse outbox: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	if data, err := os.ReadFile(s.inboxPath); err == nil {
		if err := json.Unmarshal(data, &s.inbox); err != nil {
			return fmt.Errorf("parse inbox: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	if data, err := os.ReadFile(s.offsetPath); err == nil {
		var off offsetState
		if err := json.Unmarshal(data, &off); err != nil {
			return fmt.Errorf("parse offset: %w", err)
		}
		s.updateOffset = off.UpdateOffset
	} else if !os.IsNotExist(err) {
		return err
	}

	return nil
}

// Enqueue appends an outgoing voice clip and persists outbox.json atomically.
func (s *Store) Enqueue(chatID int64, filePath string, durationSec int) (OutboxItem, error) {
	return s.EnqueueForContact(chatID, "", filePath, durationSec)
}

// EnqueueForContact appends an outgoing voice clip targeting either a Telegram chat or P2P peer key.
func (s *Store) EnqueueForContact(chatID int64, peerKey, filePath string, durationSec int) (OutboxItem, error) {
	return s.enqueue(chatID, peerKey, filePath, durationSec, false)
}

// EnqueueGroupVoice appends an outgoing group-channel voice clip targeting a specific group member's Yggdrasil peer key.
func (s *Store) EnqueueGroupVoice(chatID int64, peerKey, filePath string, durationSec int) (OutboxItem, error) {
	return s.enqueue(chatID, peerKey, filePath, durationSec, true)
}

func (s *Store) enqueue(chatID int64, peerKey, filePath string, durationSec int, isGroup bool) (OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	item := OutboxItem{
		ID:          fmt.Sprintf("%d-%d", now.UnixNano(), len(s.outbox)+1),
		ChatID:      chatID,
		PeerKey:     peerKey,
		IsGroup:     isGroup,
		FilePath:    filePath,
		DurationSec: durationSec,
		CreatedAt:   now,
	}
	s.outbox = append(s.outbox, item)
	if err := writeJSONAtomic(s.outboxPath, s.outbox); err != nil {
		s.outbox = s.outbox[:len(s.outbox)-1]
		return OutboxItem{}, err
	}
	return item, nil
}

// PendingCount returns the number of unsent voice messages in the outbox.
func (s *Store) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.outbox)
}

// SnapshotOutbox returns a copy of queued outbox items.
func (s *Store) SnapshotOutbox() []OutboxItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]OutboxItem, len(s.outbox))
	copy(cp, s.outbox)
	return cp
}

// MarkSent removes a delivered item from outbox.json and deletes its staged audio file.
func (s *Store) MarkSent(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	var filePath string
	for i, it := range s.outbox {
		if it.ID == id {
			idx = i
			filePath = it.FilePath
			break
		}
	}
	if idx < 0 {
		return nil
	}

	updated := make([]OutboxItem, 0, len(s.outbox)-1)
	updated = append(updated, s.outbox[:idx]...)
	updated = append(updated, s.outbox[idx+1:]...)

	if err := writeJSONAtomic(s.outboxPath, updated); err != nil {
		return err
	}
	s.outbox = updated
	if filePath != "" {
		_ = os.Remove(filePath)
	}
	return nil
}

// RecordAttempt increments retry metadata on a failed send attempt.
func (s *Store) RecordAttempt(id, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.outbox {
		if s.outbox[i].ID == id {
			s.outbox[i].Attempts++
			s.outbox[i].LastError = errMsg
			return writeJSONAtomic(s.outboxPath, s.outbox)
		}
	}
	return nil
}

// SetMaxClipsPerContact overrides the per-contact incoming clip cache cap (defaults to 10 when <= 0).
func (s *Store) SetMaxClipsPerContact(limit int) {
	if limit <= 0 {
		limit = DefaultMaxClipsPerContact
	}
	s.mu.Lock()
	s.maxClipsPerContact = limit
	s.mu.Unlock()
}

// MaxClipsPerContact returns the active per-contact incoming clip cache capacity.
func (s *Store) MaxClipsPerContact() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxClipsPerContact <= 0 {
		return DefaultMaxClipsPerContact
	}
	return s.maxClipsPerContact
}

// AddIncoming records a received incoming voice message (keeping up to MaxClipsPerContact clips per contact).
func (s *Store) AddIncoming(msg InboxMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	limit := s.maxClipsPerContact
	if limit <= 0 {
		limit = DefaultMaxClipsPerContact
	}

	list := s.inbox[msg.ChatID]
	for _, existing := range list {
		if existing.MessageID == msg.MessageID && msg.MessageID != 0 {
			return nil
		}
	}
	list = append(list, msg)
	var evicted []string
	if len(list) > limit {
		for _, old := range list[:len(list)-limit] {
			evicted = append(evicted, old.FilePath)
		}
		list = append([]InboxMessage(nil), list[len(list)-limit:]...)
	}
	s.inbox[msg.ChatID] = list
	if err := writeJSONAtomic(s.inboxPath, s.inbox); err != nil {
		return err
	}
	retained := make(map[string]struct{}, len(list))
	for _, kept := range list {
		if kept.FilePath != "" {
			retained[kept.FilePath] = struct{}{}
		}
	}
	for _, p := range evicted {
		if p == "" {
			continue
		}
		if _, keep := retained[p]; !keep {
			_ = os.Remove(p)
		}
	}
	return nil
}

// Clips returns the cached incoming voice clips for chatID ordered newest-first (index 0 = latest).
func (s *Store) Clips(chatID int64) []InboxMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.inbox[chatID]
	if len(list) == 0 {
		return nil
	}
	out := make([]InboxMessage, len(list))
	for i := range list {
		out[i] = list[len(list)-1-i]
	}
	return out
}

// ClipCount returns the number of cached incoming voice clips for chatID.
func (s *Store) ClipCount(chatID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.inbox[chatID])
}

// Latest returns the most recent incoming voice note for chatID, if any.
func (s *Store) Latest(chatID int64) (InboxMessage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.inbox[chatID]
	if len(list) == 0 {
		return InboxMessage{}, false
	}
	return list[len(list)-1], true
}

// OldestUnread returns the earliest received clip for chatID that still has Unread == true (FIFO order).
func (s *Store) OldestUnread(chatID int64) (InboxMessage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, msg := range s.inbox[chatID] {
		if msg.Unread {
			return msg, true
		}
	}
	return InboxMessage{}, false
}

// HasMessage reports whether a clip with messageID is already cached for chatID.
func (s *Store) HasMessage(chatID, messageID int64) bool {
	if messageID == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, msg := range s.inbox[chatID] {
		if msg.MessageID == messageID {
			return true
		}
	}
	return false
}

// MarkMessageRead clears the unread flag on one specific cached clip for chatID.
func (s *Store) MarkMessageRead(chatID, messageID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	list := s.inbox[chatID]
	changed := false
	for i := range list {
		if list[i].MessageID == messageID && list[i].Unread {
			list[i].Unread = false
			changed = true
		}
	}
	if !changed {
		return nil
	}
	s.inbox[chatID] = list
	return writeJSONAtomic(s.inboxPath, s.inbox)
}

// UnreadCount returns the number of unread voice messages for chatID.
func (s *Store) UnreadCount(chatID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, m := range s.inbox[chatID] {
		if m.Unread {
			count++
		}
	}
	return count
}

// UnreadByContact returns a map of queueKey -> unread count.
func (s *Store) UnreadByContact() map[int64]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := make(map[int64]int, len(s.inbox))
	for cid, list := range s.inbox {
		n := 0
		for _, m := range list {
			if m.Unread {
				n++
			}
		}
		if n > 0 {
			res[cid] = n
		}
	}
	return res
}

// MarkRead clears unread flags for chatID.
func (s *Store) MarkRead(chatID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	list := s.inbox[chatID]
	changed := false
	for i := range list {
		if list[i].Unread {
			list[i].Unread = false
			changed = true
		}
	}
	if !changed {
		return nil
	}
	s.inbox[chatID] = list
	return writeJSONAtomic(s.inboxPath, s.inbox)
}

// UpdateOffset returns the persisted Telegram getUpdates offset.
func (s *Store) UpdateOffset() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateOffset
}

// SetUpdateOffset persists the latest Telegram getUpdates offset.
func (s *Store) SetUpdateOffset(offset int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if offset <= s.updateOffset {
		return nil
	}
	s.updateOffset = offset
	return writeJSONAtomic(s.offsetPath, offsetState{UpdateOffset: offset})
}

// RunWorker drains the outbox with exponential backoff until ctx is canceled.
func (s *Store) RunWorker(ctx context.Context, sender SenderFn, trigger <-chan struct{}, onSent func(OutboxItem), onErr func(OutboxItem, error)) {
	backoffs := []time.Duration{
		2 * time.Second,
		5 * time.Second,
		15 * time.Second,
		30 * time.Second,
	}
	failIdx := 0

	for {
		items := s.SnapshotOutbox()
		hadError := false
		for _, item := range items {
			if ctx.Err() != nil {
				return
			}
			if _, statErr := os.Stat(item.FilePath); os.IsNotExist(statErr) {
				_ = s.MarkSent(item.ID)
				continue
			}
			if err := sender(ctx, item); err != nil {
				hadError = true
				_ = s.RecordAttempt(item.ID, err.Error())
				if onErr != nil {
					onErr(item, err)
				}
				break
			}
			_ = s.MarkSent(item.ID)
			failIdx = 0
			if onSent != nil {
				onSent(item)
			}
		}

		var wait time.Duration
		if hadError {
			wait = backoffs[failIdx]
			if failIdx < len(backoffs)-1 {
				failIdx++
			}
		} else {
			failIdx = 0
			wait = 15 * time.Second
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-trigger:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
