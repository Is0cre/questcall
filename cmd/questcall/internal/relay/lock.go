package relay

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// InstanceLockFilename is the lock file created inside a QuestCall data-dir to
// prevent concurrent UI or --daemon instances from corrupting state files.
const InstanceLockFilename = "questcall.lock"

// ErrInstanceLocked is returned when another QuestCall process holds the lock
// for the configured data directory.
var ErrInstanceLocked = errors.New("questcall data-dir is already in use by another instance")

// InstanceLockInfo holds metadata recorded in <dataDir>/questcall.lock by the lock holder.
type InstanceLockInfo struct {
	PID       int
	Mode      string
	StartedAt string
}

// ReadInstanceLockInfo reads lock-holder metadata from <dataDir>/questcall.lock.
func ReadInstanceLockInfo(dataDir string) (InstanceLockInfo, error) {
	cleaned := strings.TrimSpace(dataDir)
	if cleaned == "" {
		return InstanceLockInfo{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Clean(cleaned), InstanceLockFilename))
	if err != nil {
		return InstanceLockInfo{}, err
	}
	var info InstanceLockInfo
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "pid":
			if pid, perr := strconv.Atoi(strings.TrimSpace(v)); perr == nil {
				info.PID = pid
			}
		case "mode":
			info.Mode = strings.TrimSpace(v)
		case "started_at":
			info.StartedAt = strings.TrimSpace(v)
		}
	}
	return info, nil
}

func formatLockMetadata(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return ""
	}
	return " (" + strings.Join(fields, " ") + ")"
}
