//go:build !unix

package relay

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// InstanceLock holds an exclusive lock file marker inside dataDir.
type InstanceLock struct {
	mu   sync.Mutex
	path string
	file *os.File
}

// AcquireInstanceLock creates an exclusive questcall.lock file inside dataDir.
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
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			var holderInfo string
			if raw, rerr := os.ReadFile(lockPath); rerr == nil {
				if len(raw) > 128 {
					raw = raw[:128]
				}
				holderInfo = formatLockMetadata(string(raw))
			}
			return nil, fmt.Errorf("%w (lock=%s%s): stop the running instance or pass a different --data-dir", ErrInstanceLocked, lockPath, holderInfo)
		}
		return nil, fmt.Errorf("open instance lock %q: %w", lockPath, err)
	}

	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "ui"
	}
	_, _ = f.WriteString(fmt.Sprintf("pid=%d\nmode=%s\nstarted_at=%s\n", os.Getpid(), mode, time.Now().UTC().Format(time.RFC3339)))
	_ = f.Sync()
	return &InstanceLock{path: lockPath, file: f}, nil
}

// Path returns the filesystem path of the held lock file.
func (l *InstanceLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release closes and removes the exclusive lock file (safe to call multiple times).
func (l *InstanceLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	closeErr := l.file.Close()
	removeErr := os.Remove(l.path)
	l.file = nil
	if closeErr != nil {
		return closeErr
	}
	if removeErr != nil && !os.IsNotExist(removeErr) {
		return removeErr
	}
	return nil
}
