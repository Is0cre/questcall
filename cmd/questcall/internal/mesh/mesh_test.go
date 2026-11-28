package mesh

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIdentityPersistenceAndInviteLinks(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "device_key.json")

	id1, err := LoadOrCreateIdentity(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateIdentity create: %v", err)
	}
	if len(id1.PublicKeyHex) != 64 || !strings.HasPrefix(id1.YggIPv6, "2") {
		t.Fatalf("unexpected identity: %+v", id1)
	}

	id2, err := LoadOrCreateIdentity(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateIdentity reload: %v", err)
	}
	if id1.PublicKeyHex != id2.PublicKeyHex || id1.YggIPv6 != id2.YggIPv6 {
		t.Fatalf("identity did not persist cleanly: %s != %s", id1.PublicKeyHex, id2.PublicKeyHex)
	}

	link := FormatInviteLink(id1.PublicKeyHex, "tcp://192.168.1.42:51234")
	gotPub, gotURI, err := ParseInviteLink(link)
	if err != nil {
		t.Fatalf("ParseInviteLink: %v", err)
	}
	if gotPub != id1.PublicKeyHex || gotURI != "tcp://192.168.1.42:51234" {
		t.Fatalf("parsed (%q, %q)", gotPub, gotURI)
	}

	if _, _, err := ParseInviteLink("https://example.com"); err == nil {
		t.Fatal("expected invalid invite link error")
	}
}

func TestParseLANBeacon(t *testing.T) {
	id, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"app":"questcall","name":"Leo","avatar":"preset:robot","public_key":"` + id.PublicKeyHex + `","ygg_ipv6":"` + id.YggIPv6 + `","lan_ip":"","web_port":8080,"ygg_port":43210}`)
	peer, err := ParseLANBeacon(raw, "192.168.1.88")
	if err != nil {
		t.Fatalf("ParseLANBeacon: %v", err)
	}
	if peer.LANIP != "192.168.1.88" || peer.PeerURI() != "tcp://192.168.1.88:43210" || peer.Name != "Leo" {
		t.Fatalf("unexpected peer: %+v", peer)
	}
}

func TestTwoNodeYggdrasilPresenceVoiceAndNetplayTunnel(t *testing.T) {
	idA, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	idB, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}

	inboxB := t.TempDir()
	rxVoiceCh := make(chan IncomingVoice, 1)

	nodeB, err := NewNode(NodeConfig{
		Identity:     idB,
		ProfileName:  "Leo",
		ListenAddrs:  []string{"tcp://127.0.0.1:0"},
		AllowedPeers: []string{idA.PublicKeyHex},
		InboxDir:     inboxB,
		OnVoiceReceived: func(v IncomingVoice) {
			rxVoiceCh <- v
		},
	})
	if err != nil {
		t.Fatalf("NewNode B: %v", err)
	}
	defer nodeB.Close()

	nodeA, err := NewNode(NodeConfig{
		Identity:     idA,
		ProfileName:  "Mira",
		ListenAddrs:  []string{"tcp://127.0.0.1:0"},
		Peers:        []string{nodeB.ListenURI()},
		AllowedPeers: []string{idB.PublicKeyHex},
		InboxDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewNode A: %v", err)
	}
	defer nodeA.Close()

	// Wait for Yggdrasil session + presence ping/pong handshake over localhost peer link.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		_ = nodeA.PingPeer(idB.PublicKeyHex)
		if nodeA.PeerPresence(idB.PublicKeyHex) != PresenceOffline {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st := nodeA.PeerPresence(idB.PublicKeyHex); st == PresenceOffline {
		t.Fatalf("expected nodeB presence to become ONLINE, got %s", st)
	}

	// 1. Direct P2P encrypted voice transfer (>16KB multi-chunk)
	payload := bytes.Repeat([]byte("QUESTCALL-VOICE-FRAME-0123456789"), 700)
	voicePath := filepath.Join(t.TempDir(), "clip.wav")
	if err := os.WriteFile(voicePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := nodeA.SendVoice(ctx, idB.PublicKeyHex, voicePath, 3); err != nil {
		t.Fatalf("SendVoice: %v", err)
	}
	select {
	case rx := <-rxVoiceCh:
		gotBytes, err := os.ReadFile(rx.FilePath)
		if err != nil {
			t.Fatalf("read received voice: %v", err)
		}
		if !bytes.Equal(gotBytes, payload) {
			t.Fatalf("voice payload mismatch: got %d bytes, want %d", len(gotBytes), len(payload))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for P2P voice callback on nodeB")
	}

	// 2. RetroArch Netplay TCP + UDP tunnel round-trip:
	// Local Client -> nodeA Netplay listener (127.0.0.1:0) -> Yggdrasil -> nodeB -> Mock RetroArch Echo Server -> back to Client
	mockTCP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mockTCP.Close()
	go func() {
		for {
			c, err := mockTCP.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	tcpAddr := mockTCP.Addr().(*net.TCPAddr)
	mockUDP, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: tcpAddr.Port})
	if err != nil {
		t.Fatal(err)
	}
	defer mockUDP.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, ra, err := mockUDP.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = mockUDP.WriteToUDP(buf[:n], ra)
		}
	}()

	nodeB.SetNetplayTargetAddr(mockTCP.Addr().String())
	tunnelAddr, err := nodeA.Netplay().Start(idB.PublicKeyHex, "Leo", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Netplay.Start: %v", err)
	}
	defer nodeA.Netplay().Stop()

	// Test TCP forwarding
	tc, err := net.DialTimeout("tcp", tunnelAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial netplay tcp tunnel: %v", err)
	}
	defer tc.Close()
	wantTCP := []byte("RETROARCH_NETPLAY_TCP_SYNC_OK")
	if _, err := tc.Write(wantTCP); err != nil {
		t.Fatal(err)
	}
	_ = tc.SetReadDeadline(time.Now().Add(5 * time.Second))
	gotTCP := make([]byte, len(wantTCP))
	if _, err := io.ReadFull(tc, gotTCP); err != nil {
		t.Fatalf("read netplay tcp reply: %v", err)
	}
	if !bytes.Equal(gotTCP, wantTCP) {
		t.Fatalf("netplay tcp echo = %q, want %q", gotTCP, wantTCP)
	}

	// Test UDP forwarding
	uc, err := net.DialTimeout("udp", tunnelAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial netplay udp tunnel: %v", err)
	}
	defer uc.Close()
	wantUDP := []byte("RETROARCH_UDP_PING")
	if _, err := uc.Write(wantUDP); err != nil {
		t.Fatal(err)
	}
	_ = uc.SetReadDeadline(time.Now().Add(5 * time.Second))
	gotUDP := make([]byte, len(wantUDP))
	if _, err := io.ReadFull(uc, gotUDP); err != nil {
		t.Fatalf("read netplay udp reply: %v", err)
	}
	if !bytes.Equal(gotUDP, wantUDP) {
		t.Fatalf("netplay udp echo = %q, want %q", gotUDP, wantUDP)
	}

	st := nodeA.Netplay().Status()
	if !st.Active || st.BytesTX == 0 || st.BytesRX == 0 {
		t.Fatalf("unexpected netplay status: %+v", st)
	}
}

func TestUnpairedPeerRejectedForVoiceAndNetplay(t *testing.T) {
	idAllowed, _ := GenerateIdentity()
	idHost, _ := GenerateIdentity()
	idRogue, _ := GenerateIdentity()

	rxCh := make(chan IncomingVoice, 1)
	host, err := NewNode(NodeConfig{
		Identity:     idHost,
		ProfileName:  "Host",
		ListenAddrs:  []string{"tcp://127.0.0.1:0"},
		AllowedPeers: []string{idAllowed.PublicKeyHex},
		InboxDir:     t.TempDir(),
		OnVoiceReceived: func(v IncomingVoice) {
			rxCh <- v
		},
	})
	if err != nil {
		t.Fatalf("NewNode host: %v", err)
	}
	defer host.Close()

	rogue, err := NewNode(NodeConfig{
		Identity:    idRogue,
		ProfileName: "Rogue",
		ListenAddrs: []string{"tcp://127.0.0.1:0"},
		Peers:       []string{host.ListenURI()},
		InboxDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewNode rogue: %v", err)
	}
	defer rogue.Close()

	// 1. Rogue must be rejected when attempting P2P voice delivery.
	voicePath := filepath.Join(t.TempDir(), "rogue.wav")
	if err := os.WriteFile(voicePath, []byte("ROGUE-VOICE-PAYLOAD"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	if err := rogue.SendVoice(ctx, idHost.PublicKeyHex, voicePath, 1); err == nil {
		t.Fatal("expected rogue SendVoice to fail without allowlist authorization")
	}
	select {
	case v := <-rxCh:
		t.Fatalf("unexpected unauthorized voice delivered: %+v", v)
	default:
	}

	// 2. Rogue must be rejected when attempting RetroArch Netplay TCP + UDP tunneling.
	var mockHit int
	mockTCP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mockTCP.Close()
	go func() {
		for {
			c, err := mockTCP.Accept()
			if err != nil {
				return
			}
			mockHit++
			_ = c.Close()
		}
	}()
	tcpAddr := mockTCP.Addr().(*net.TCPAddr)
	mockUDP, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: tcpAddr.Port})
	if err != nil {
		t.Fatal(err)
	}
	defer mockUDP.Close()
	go func() {
		buf := make([]byte, 256)
		for {
			if _, _, err := mockUDP.ReadFromUDP(buf); err != nil {
				return
			}
			mockHit++
		}
	}()
	host.SetNetplayTargetAddr(mockTCP.Addr().String())

	tunnelAddr, err := rogue.Netplay().Start(idHost.PublicKeyHex, "Host", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("rogue Netplay.Start: %v", err)
	}
	defer rogue.Netplay().Stop()

	if tc, err := net.DialTimeout("tcp", tunnelAddr, time.Second); err == nil {
		_, _ = tc.Write([]byte("ROGUE_NETPLAY"))
		_ = tc.Close()
	}
	if uc, err := net.DialTimeout("udp", tunnelAddr, time.Second); err == nil {
		_, _ = uc.Write([]byte("ROGUE_UDP"))
		_ = uc.Close()
	}
	time.Sleep(300 * time.Millisecond)
	if mockHit != 0 {
		t.Fatalf("expected 0 Netplay connections reached from unauthorized peer, got %d", mockHit)
	}
}

func TestSameHostLANDiscovery(t *testing.T) {
	idA, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	idB, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}

	const discoveryPort = 55497
	nodeA, err := NewNode(NodeConfig{
		Identity:           idA,
		ProfileName:        "Mira",
		ProfileAvatar:      "preset:fox",
		ListenAddrs:        []string{"tcp://127.0.0.1:0"},
		EnableLANDiscovery: true,
		LANDiscoveryPort:   discoveryPort,
		WebSetupPort:       18081,
		InboxDir:           t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewNode A: %v", err)
	}
	defer nodeA.Close()

	nodeB, err := NewNode(NodeConfig{
		Identity:           idB,
		ProfileName:        "Leo",
		ProfileAvatar:      "preset:robot",
		ListenAddrs:        []string{"tcp://127.0.0.1:0"},
		EnableLANDiscovery: true,
		LANDiscoveryPort:   discoveryPort,
		WebSetupPort:       18082,
		InboxDir:           t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewNode B: %v", err)
	}
	defer nodeB.Close()

	// By default (BroadcastLANName=false), beacons use anonymous QuestCall-XXXX names.
	wantAnonB := "QuestCall-" + strings.ToUpper(idB.PublicKeyHex[:4])
	wantAnonA := "QuestCall-" + strings.ToUpper(idA.PublicKeyHex[:4])

	deadline := time.Now().Add(5 * time.Second)
	var peersA, peersB []NearbyPeer
	for time.Now().Before(deadline) {
		peersA = nodeA.NearbyPeers()
		peersB = nodeB.NearbyPeers()
		if len(peersA) >= 1 && len(peersB) >= 1 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(peersA) != 1 || len(peersB) != 1 {
		t.Fatalf("expected 1 peer each, got A=%d B=%d", len(peersA), len(peersB))
	}

	gotB := peersA[0]
	if gotB.Name != wantAnonB || gotB.PublicKey != idB.PublicKeyHex || gotB.YggIPv6 != idB.YggIPv6 || gotB.WebPort != 18082 || gotB.YggPort <= 0 {
		t.Fatalf("nodeA discovered unexpected anon peerB details: %+v (want name %q)", gotB, wantAnonB)
	}
	gotA := peersB[0]
	if gotA.Name != wantAnonA || gotA.PublicKey != idA.PublicKeyHex || gotA.YggIPv6 != idA.YggIPv6 || gotA.WebPort != 18081 || gotA.YggPort <= 0 {
		t.Fatalf("nodeB discovered unexpected anon peerA details: %+v (want name %q)", gotA, wantAnonA)
	}

	// Opting in updates subsequent beacons with configured display names.
	nodeA.SetBroadcastLANName(true)
	nodeB.SetBroadcastLANName(true)
	deadline2 := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline2) {
		pA := nodeA.NearbyPeers()
		pB := nodeB.NearbyPeers()
		if len(pA) == 1 && len(pB) == 1 && pA[0].Name == "Leo" && pB[0].Name == "Mira" {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("expected opt-in BroadcastLANName to propagate Leo/Mira, got A=%+v B=%+v", nodeA.NearbyPeers(), nodeB.NearbyPeers())
}

func TestGroupVoiceFanoutAndStrictAuthorization(t *testing.T) {
	idA, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	idB, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	idC, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}

	rxB := make(chan IncomingVoice, 4)
	rxC := make(chan IncomingVoice, 4)

	// B has group chat disabled by default despite A being in AllowedPeers.
	nodeB, err := NewNode(NodeConfig{
		Identity:         idB,
		ProfileName:      "Bob",
		ListenAddrs:      []string{"tcp://127.0.0.1:0"},
		AllowedPeers:     []string{idA.PublicKeyHex, idC.PublicKeyHex},
		GroupChatEnabled: false,
		GroupMembers:     []string{idA.PublicKeyHex},
		InboxDir:         t.TempDir(),
		OnVoiceReceived: func(v IncomingVoice) {
			rxB <- v
		},
	})
	if err != nil {
		t.Fatalf("NewNode B: %v", err)
	}
	defer nodeB.Close()

	// C has group chat enabled with A as an authorized group member.
	nodeC, err := NewNode(NodeConfig{
		Identity:         idC,
		ProfileName:      "Cara",
		ListenAddrs:      []string{"tcp://127.0.0.1:0"},
		AllowedPeers:     []string{idA.PublicKeyHex, idB.PublicKeyHex},
		GroupChatEnabled: true,
		GroupMembers:     []string{idA.PublicKeyHex},
		InboxDir:         t.TempDir(),
		OnVoiceReceived: func(v IncomingVoice) {
			rxC <- v
		},
	})
	if err != nil {
		t.Fatalf("NewNode C: %v", err)
	}
	defer nodeC.Close()

	nodeA, err := NewNode(NodeConfig{
		Identity:         idA,
		ProfileName:      "Alice",
		ListenAddrs:      []string{"tcp://127.0.0.1:0"},
		Peers:            []string{nodeB.ListenURI(), nodeC.ListenURI()},
		AllowedPeers:     []string{idB.PublicKeyHex, idC.PublicKeyHex},
		GroupChatEnabled: true,
		GroupMembers:     []string{idB.PublicKeyHex, idC.PublicKeyHex},
		InboxDir:         t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewNode A: %v", err)
	}
	defer nodeA.Close()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		_ = nodeA.PingPeer(idB.PublicKeyHex)
		_ = nodeA.PingPeer(idC.PublicKeyHex)
		if nodeA.PeerPresence(idB.PublicKeyHex) != PresenceOffline && nodeA.PeerPresence(idC.PublicKeyHex) != PresenceOffline {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if nodeA.PeerPresence(idB.PublicKeyHex) == PresenceOffline || nodeA.PeerPresence(idC.PublicKeyHex) == PresenceOffline {
		t.Fatalf("peers did not come online: B=%s C=%s", nodeA.PeerPresence(idB.PublicKeyHex), nodeA.PeerPresence(idC.PublicKeyHex))
	}

	payload := bytes.Repeat([]byte("GROUP-VOICE-CLIP-"), 200)
	clipPath := filepath.Join(t.TempDir(), "group.wav")
	if err := os.WriteFile(clipPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Fan-out: B rejects (group disabled locally), C accepts with IsGroup=true.
	errs := nodeA.SendGroupVoiceFanout(ctx, []string{idB.PublicKeyHex, idC.PublicKeyHex}, clipPath, 2)
	if errs[idB.PublicKeyHex] == nil {
		t.Fatalf("expected B with group_chat_enabled=false to reject group voice")
	}
	if errs[idC.PublicKeyHex] != nil {
		t.Fatalf("expected C to accept group voice, got err: %v", errs[idC.PublicKeyHex])
	}
	select {
	case v := <-rxC:
		if !v.IsGroup || v.SenderPubHex != idA.PublicKeyHex {
			t.Fatalf("unexpected incoming group voice on C: %+v", v)
		}
		got, err := os.ReadFile(v.FilePath)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch on C: err=%v len=%d", err, len(got))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for group voice on C")
	}
	select {
	case v := <-rxB:
		t.Fatalf("disabled node B unexpectedly accepted group voice: %+v", v)
	case <-time.After(250 * time.Millisecond):
	}

	// 2. Enable group chat on B, but omit A from GroupMembers -> B must still reject A.
	nodeB.SetGroupConfig(true, []string{idC.PublicKeyHex})
	if err := nodeA.SendGroupVoice(ctx, idB.PublicKeyHex, clipPath, 2); err == nil {
		t.Fatal("expected B to reject group voice from non-member A")
	}
	select {
	case v := <-rxB:
		t.Fatalf("non-member group voice delivered on B: %+v", v)
	case <-time.After(250 * time.Millisecond):
	}

	// 3. Add A to B's GroupMembers -> fan-out delivers directly to both B and C.
	nodeB.SetGroupConfig(true, []string{idA.PublicKeyHex, idC.PublicKeyHex})
	errs2 := nodeA.SendGroupVoiceFanout(ctx, []string{idB.PublicKeyHex, idC.PublicKeyHex}, clipPath, 2)
	if len(errs2) != 0 {
		t.Fatalf("expected fan-out to succeed for both members, got errs=%v", errs2)
	}
	for _, tc := range []struct {
		name string
		ch   <-chan IncomingVoice
	}{{"B", rxB}, {"C", rxC}} {
		select {
		case v := <-tc.ch:
			if !v.IsGroup || v.SenderPubHex != idA.PublicKeyHex {
				t.Fatalf("unexpected voice on %s: %+v", tc.name, v)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for fan-out clip on %s", tc.name)
		}
	}
}
