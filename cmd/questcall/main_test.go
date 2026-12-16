package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
)

func reserveDaemonTestPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestRunDaemonStartupLockContentionPermissionsAndShutdown(t *testing.T) {
	base := t.TempDir()
	confDir := filepath.Join(base, "conf")
	dataDir := filepath.Join(base, "data")
	cfgPath := filepath.Join(confDir, "config.json")
	contactsPath := filepath.Join(confDir, "contacts.json")

	peerID, err := mesh.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}

	netPort := reserveDaemonTestPort(t)
	cfg := config.DefaultConfig()
	cfg.DataDir = dataDir
	cfg.DeviceKeyPath = filepath.Join(dataDir, "device_key.json")
	cfg.EnableMulticast = false
	cfg.YggdrasilPeers = []string{}
	cfg.NetplayPort = netPort
	if err := config.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := config.SaveContacts(contactsPath, []config.Contact{
		{Name: "Alex", PublicKey: peerID.PublicKeyHex},
	}); err != nil {
		t.Fatalf("SaveContacts: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan daemonReadyInfo, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runDaemon(ctx, daemonOptions{
			ConfigPath:          cfgPath,
			ContactsPath:        contactsPath,
			DataDirOverride:     dataDir,
			NetplayPeer:         "Alex",
			DisableLANDiscovery: true,
			MockAudio:           true,
			OnReady: func(info daemonReadyInfo) {
				readyCh <- info
			},
		})
	}()

	var ready daemonReadyInfo
	select {
	case ready = <-readyCh:
	case rerr := <-errCh:
		t.Fatalf("daemon exited prematurely: %v", rerr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon readiness")
	}

	if ready.YggIPv6 == "" || ready.PublicKey == "" || ready.NetplayAddr == "" {
		t.Fatalf("expected initialized daemon addresses, got %+v", ready)
	}

	// Verify 0700 directory and 0600 file permissions are preserved.
	if info, err := os.Stat(dataDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("dataDir perm=%v err=%v, want 0700", info, err)
	}
	for _, p := range []string{
		filepath.Join(dataDir, relay.InstanceLockFilename),
		filepath.Join(dataDir, "device_key.json"),
		cfgPath,
		contactsPath,
	} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %q: %v", p, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%q perm = %o, want 600", p, perm)
		}
	}

	// Second daemon instance against the same --data-dir must be rejected cleanly.
	dupErr := runDaemon(context.Background(), daemonOptions{
		ConfigPath:          cfgPath,
		ContactsPath:        contactsPath,
		DataDirOverride:     dataDir,
		DisableLANDiscovery: true,
		MockAudio:           true,
	})
	if !errors.Is(dupErr, relay.ErrInstanceLocked) {
		t.Fatalf("duplicate daemon error = %v, want ErrInstanceLocked", dupErr)
	}

	// Simulate SIGINT/SIGTERM cancellation -> clean shutdown & lock release.
	cancel()
	select {
	case rerr := <-errCh:
		if rerr != nil {
			t.Fatalf("runDaemon returned error on shutdown: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon shutdown")
	}

	// Instance lock must be released once the daemon exits.
	lockAfter, err := relay.AcquireInstanceLock(dataDir, "ui")
	if err != nil {
		t.Fatalf("expected instance lock to be free after daemon exit: %v", err)
	}
	_ = lockAfter.Release()
}

func TestAcquireUILockRejectsNonDaemonHolder(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	uiLock, err := relay.AcquireInstanceLock(dataDir, "ui")
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer func() { _ = uiLock.Release() }()

	if _, err := acquireUILockWithDaemonTakeover(dataDir, "ui"); !errors.Is(err, relay.ErrInstanceLocked) {
		t.Fatalf("expected ErrInstanceLocked when holder is mode=ui, got %v", err)
	}
}
