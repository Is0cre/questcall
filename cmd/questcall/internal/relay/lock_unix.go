//go:build unix

package relay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// InstanceLock holds an advisory exclusive flock on <dataDir>/questcall.lock
// so only one QuestCall UI or --daemon process mutates a data directory at a time.
type InstanceLock struct {
	mu   sync.Mutex
	path string
	file *os.File
}

// AcquireInstanceLock creates or opens questcall.lock inside dataDir with 0700/0600
// permissions and acquires a non-blocking exclusive advisory lock.
func AcquireInstanceLock(dataDir, mode string) (*InstanceLock, error) {
	cleaned := strings.TrimSpace(dataDir)
	if cleaned == "" {
		return nil, fmt.Errorf("data-dir path cannot be empty")
	}
	cleaned = filepath.Clean(cleaned)
	if err := os.MkdirAll(cleaned, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir data-dir %q: %w", cleaned, err)
	}

	lockPath := filepath.Join(cleaned, InstanceLockFilename)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock %q: %w", lockPath, err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("chmod instance lock %q: %w", lockPath, err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		var holderInfo string
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			if raw, rerr := os.ReadFile(lockPath); rerr == nil {
				if len(raw) > 128 {
					raw = raw[:128]
				}
				holderInfo = formatLockMetadata(string(raw))
			}
			_ = f.Close()
			return nil, fmt.Errorf("%w (lock=%s%s): stop the running instance or pass a different --data-dir", ErrInstanceLocked, lockPath, holderInfo)
		}
		_ = f.Close()
		return nil, fmt.Errorf("lock instance file %q: %w", lockPath, err)
	}

	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "ui"
	}
	meta := fmt.Sprintf("pid=%d\nmode=%s\nstarted_at=%s\n", os.Getpid(), mode, time.Now().UTC().Format(time.RFC3339))
	if err := f.Truncate(0); err == nil {
		_, _ = f.Seek(0, 0)
		_, _ = f.WriteString(meta)
		_ = f.Sync()
	}

	return &InstanceLock{
		path: lockPath,
		file: f,
	}, nil
}

// Path returns the filesystem path of the held lock file.
func (l *InstanceLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release unlocks and closes the instance lock file (safe to call multiple times).
func (l *InstanceLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
