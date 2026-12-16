package relay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstanceLockPreventsDuplicateAndPreservesPermissions(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")

	lock1, err := AcquireInstanceLock(dataDir, "daemon")
	if err != nil {
		t.Fatalf("AcquireInstanceLock(daemon): %v", err)
	}
	defer func() { _ = lock1.Release() }()

	dirInfo, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("stat dataDir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("dataDir perm = %o, want 700", perm)
	}

	lockInfo, err := os.Stat(lock1.Path())
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if perm := lockInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("lock file perm = %o, want 600", perm)
	}

	info, err := ReadInstanceLockInfo(dataDir)
	if err != nil {
		t.Fatalf("ReadInstanceLockInfo: %v", err)
	}
	if info.PID != os.Getpid() || info.Mode != "daemon" || info.StartedAt == "" {
		t.Fatalf("unexpected lock metadata: %+v (want pid=%d mode=daemon)", info, os.Getpid())
	}

	lock2, err := AcquireInstanceLock(dataDir, "ui")
	if !errors.Is(err, ErrInstanceLocked) {
		if lock2 != nil {
			_ = lock2.Release()
		}
		t.Fatalf("second AcquireInstanceLock err = %v, want ErrInstanceLocked", err)
	}
	wantPID := fmt.Sprintf("pid=%d", os.Getpid())
	if !strings.Contains(err.Error(), "mode=daemon") || !strings.Contains(err.Error(), wantPID) {
		t.Fatalf("unexpected lock error details: %v", err)
	}

	if err := lock1.Release(); err != nil {
		t.Fatalf("first Release: %v", err)
	}
	if err := lock1.Release(); err != nil {
		t.Fatalf("idempotent second Release: %v", err)
	}

	lock3, err := AcquireInstanceLock(dataDir, "ui")
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	if err := lock3.Release(); err != nil {
		t.Fatalf("release re-acquired lock: %v", err)
	}
}
