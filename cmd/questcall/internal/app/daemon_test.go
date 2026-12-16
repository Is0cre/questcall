package app

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
)

func reserveFreeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestDaemonHeadlessLifecycleVoiceCachingAndNetplay(t *testing.T) {
	baseDir := t.TempDir()
	dataDir := filepath.Join(baseDir, "data")
	st, err := relay.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}

	peerID, err := mesh.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	myID, err := mesh.LoadOrCreateIdentity(filepath.Join(dataDir, "device_key.json"))
	if err != nil {
		t.Fatal(err)
	}

	contacts := []config.Contact{
		{Name: "Alex", PublicKey: peerID.PublicKeyHex},
	}

	netPort := reserveFreeLocalPort(t)
	cfg := config.DefaultConfig()
	cfg.DataDir = dataDir
	cfg.YggdrasilPeers = nil
	cfg.EnableMulticast = false
	cfg.NetplayPort = netPort

	node, err := mesh.NewNode(mesh.NodeConfig{
		Identity:           myID,
		ListenAddrs:        []string{"tcp://127.0.0.1:0"},
		EnableMulticast:    false,
		EnableLANDiscovery: false,
		AllowedPeers:       []string{peerID.PublicKeyHex},
		NetplayTargetAddr:  "127.0.0.1:55435",
		InboxDir:           st.InboxDir(),
	})
	if err != nil {
		t.Fatalf("mesh.NewNode: %v", err)
	}
	defer node.Close()

	d := NewDaemonWithChime(cfg, contacts, st, nil, true)
	if !d.daemon || d.backend != nil || d.rec != nil || d.bg != nil || d.player == nil {
		t.Fatalf("expected headless daemon without UI/recorder/background resources and with chime player")
	}
	d.SetMesh(node)

	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- d.RunDaemon(ctx)
	}()

	// Incoming P2P voice clip is cached atomically with 0600 permissions inside 0700 dir.
	voicePath := filepath.Join(st.InboxDir(), "p2p-alex-1.wav")
	if err := os.WriteFile(voicePath, []byte("WAVE"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.OnMeshVoice(mesh.IncomingVoice{
		SenderPubHex: peerID.PublicKeyHex,
		FilePath:     voicePath,
		DurationSec:  3,
		ReceivedAt:   time.Now(),
	})
	if got := st.UnreadCount(contacts[0].QueueKey()); got != 1 {
		t.Fatalf("UnreadCount after OnMeshVoice = %d, want 1", got)
	}
	if got := d.player.ChimeCount(); got != 1 {
		t.Fatalf("daemon ChimeCount after incoming voice = %d, want 1", got)
	}
	inboxInfo, err := os.Stat(filepath.Join(dataDir, "inbox.json"))
	if err != nil {
		t.Fatalf("stat inbox.json: %v", err)
	}
	if perm := inboxInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("inbox.json perm = %o, want 600", perm)
	}

	// Start client-side Netplay tunnel for paired handheld peer and verify active listener.
	addr, err := d.StartNetplayPeer("alex")
	if err != nil {
		t.Fatalf("StartNetplayPeer: %v", err)
	}
	stNet := node.Netplay().Status()
	if !stNet.Active || stNet.ListenAddr != addr || stNet.PeerPubHex != peerID.PublicKeyHex {
		t.Fatalf("unexpected active netplay status: %+v (want addr=%s)", stNet, addr)
	}
	if _, err := d.StartNetplayPeer("unknown-peer"); err == nil {
		t.Fatal("expected error when starting Netplay tunnel for unknown peer")
	}

	// Graceful shutdown on context cancel stops workers and closes Netplay tunnel.
	cancel()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("RunDaemon returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RunDaemon to stop")
	}
	if node.Netplay().Status().Active {
		t.Fatal("expected Netplay tunnel to stop on daemon shutdown")
	}
}
