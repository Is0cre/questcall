//go:build !unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func spawnDetachedDaemon(exePath, cfgPath, contactsPath, dataDir, netplayPeer string) (int, string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return 0, "", fmt.Errorf("mkdir daemon data-dir %q: %w", dataDir, err)
	}
	logPath := filepath.Join(dataDir, "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, "", fmt.Errorf("open daemon log %q: %w", logPath, err)
	}
	_ = logFile.Chmod(0o600)

	args := []string{
		"--daemon",
		"--config", cfgPath,
		"--contacts", contactsPath,
		"--data-dir", dataDir,
	}
	if peer := strings.TrimSpace(netplayPeer); peer != "" {
		args = append(args, "--netplay-peer", peer)
	}

	cmd := exec.Command(exePath, args...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return 0, "", fmt.Errorf("start detached daemon: %w", err)
	}
	pid := cmd.Process.Pid
	_ = logFile.Close()
	_ = cmd.Process.Release()
	return pid, logPath, nil
}

func stopDaemonHolderIfMatching(_ string, _ time.Duration) bool {
	return false
}
