//go:build unix

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return 0, "", fmt.Errorf("start detached daemon: %w", err)
	}
	pid := cmd.Process.Pid
	_ = logFile.Close()
	_ = cmd.Process.Release()
	return pid, logPath, nil
}

func stopDaemonHolderIfMatching(dataDir string, timeout time.Duration) bool {
	info, err := relay.ReadInstanceLockInfo(dataDir)
	if err != nil || info.Mode != "daemon" || info.PID <= 0 || info.PID == os.Getpid() {
		return false
	}

	if runtime.GOOS == "linux" {
		cmdline, rerr := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", info.PID))
		if rerr != nil || !bytes.Contains(bytes.ToLower(cmdline), []byte("questcall")) {
			return false
		}
	}

	if err := syscall.Kill(info.PID, syscall.SIGTERM); err != nil {
		return false
	}

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(info.PID, 0)
		if err != nil {
			return true
		}
		time.Sleep(40 * time.Millisecond)
	}
	return false
}
