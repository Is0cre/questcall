package mesh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	iwt "github.com/Arceliar/ironwood/types"
	golog "github.com/gologme/log"
	yggconfig "github.com/yggdrasil-network/yggdrasil-go/src/config"
	"github.com/yggdrasil-network/yggdrasil-go/src/core"
	"github.com/yggdrasil-network/yggdrasil-go/src/multicast"
)

// IncomingVoice describes a completed P2P encrypted voice clip received over Yggdrasil.
type IncomingVoice struct {
	SenderPubHex string
	FilePath     string
	DurationSec  int
	ReceivedAt   time.Time
	IsGroup      bool
}

// NodeConfig configures an embedded QuestCall Yggdrasil + LAN mesh node.
type NodeConfig struct {
	Identity           DeviceIdentity
	ProfileName        string
	ProfileAvatar      string
	ListenAddrs        []string
	Peers              []string
	EnableMulticast    bool
	EnableLANDiscovery bool
	BroadcastLANName   bool
	GroupChatEnabled   bool
	GroupMembers       []string
	AllowedPeers       []string
	LANDiscoveryPort   int
	WebSetupPort       int
	NetplayTargetAddr  string
	InboxDir           string
	OnVoiceReceived    func(IncomingVoice)
	OnPresenceChange   func(pubHex string, status Presence)
}

type voiceAssembly struct {
	start      voiceStartPacket
	chunks     map[uint32][]byte
	senderHex  string
	updatedAt  time.Time
}

// Node embeds a pure-Go userspace Yggdrasil node, link-local multicast peering,
// UDP LAN beacon discovery, P2P voice transport, and RetroArch Netplay tunnel.
type Node struct {
	cfg        NodeConfig
	identity   DeviceIdentity
	coreNode   *core.Core
	mcast      *multicast.Multicast
	netplay    *NetplayTunnel
	pairingPIN string
	ctx        context.Context
	cancel     context.CancelFunc

	mu               sync.RWMutex
	profileName      string
	profileAvatar    string
	broadcastLANName bool
	groupChatEnabled bool
	groupMembers     map[string]struct{}
	allowedPeers     map[string]struct{}
	listenURI        string
	netplayTarget    string
	nearby        map[string]NearbyPeer
	presence      map[string]Presence
	presenceAt    map[string]time.Time
	sessionAt     map[string]time.Time
	voiceRx       map[string]*voiceAssembly
	voiceAcks     map[[16]byte]chan voiceAckPacket
}

// NewNode starts an embedded Yggdrasil Core node with optional multicast, LAN discovery, and peers.
func NewNode(cfg NodeConfig) (*Node, error) {
	if len(cfg.Identity.PrivateKey) != ed25519.PrivateKeySize {
		id, err := GenerateIdentity()
		if err != nil {
			return nil, err
		}
		cfg.Identity = id
	}
	if cfg.WebSetupPort <= 0 {
		cfg.WebSetupPort = 8080
	}
	if cfg.NetplayTargetAddr == "" {
		cfg.NetplayTargetAddr = fmt.Sprintf("127.0.0.1:%d", DefaultNetplayPort)
	}

	var ycfg yggconfig.NodeConfig
	ycfg.PrivateKey = yggconfig.KeyBytes(cfg.Identity.PrivateKey)
	if err := ycfg.GenerateSelfSignedCertificate(); err != nil {
		return nil, fmt.Errorf("generate yggdrasil cert: %w", err)
	}

	opts := []core.SetupOption{
		core.NodeInfoPrivacy(true),
		core.NodeInfo{
			"app": "questcall",
		},
	}
	for _, p := range cfg.Peers {
		p = strings.TrimSpace(p)
		if p != "" {
			opts = append(opts, core.Peer{URI: p})
		}
	}

	silentLog := golog.New(io.Discard, "", 0)
	c, err := core.New(ycfg.Certificate, silentLog, opts...)
	if err != nil {
		return nil, fmt.Errorf("start yggdrasil core: %w", err)
	}

	listenAddrs := cfg.ListenAddrs
	if len(listenAddrs) == 0 {
		listenAddrs = []string{"tcp://0.0.0.0:0"}
	}
	var boundURI string
	for _, la := range listenAddrs {
		u, parseErr := url.Parse(la)
		if parseErr != nil {
			continue
		}
		ln, lerr := c.Listen(u, "")
		if lerr != nil {
			continue
		}
		if boundURI == "" && ln != nil && ln.Addr() != nil {
			scheme := u.Scheme
			if scheme == "" {
				scheme = "tcp"
			}
			boundURI = scheme + "://" + ln.Addr().String()
		}
	}

	pin, err := generateFourDigitPIN()
	if err != nil {
		c.Stop()
		return nil, err
	}

	allowed := make(map[string]struct{}, len(cfg.AllowedPeers))
	for _, k := range cfg.AllowedPeers {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk != "" {
			allowed[nk] = struct{}{}
		}
	}
	groupAllowed := make(map[string]struct{}, len(cfg.GroupMembers))
	for _, k := range cfg.GroupMembers {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk != "" {
			groupAllowed[nk] = struct{}{}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	n := &Node{
		cfg:              cfg,
		identity:         cfg.Identity,
		coreNode:         c,
		pairingPIN:       pin,
		ctx:              ctx,
		cancel:           cancel,
		profileName:      cfg.ProfileName,
		profileAvatar:    cfg.ProfileAvatar,
		broadcastLANName: cfg.BroadcastLANName,
		groupChatEnabled: cfg.GroupChatEnabled,
		groupMembers:     groupAllowed,
		allowedPeers:     allowed,
		listenURI:        boundURI,
		netplayTarget:    cfg.NetplayTargetAddr,
		nearby:           make(map[string]NearbyPeer),
		presence:         make(map[string]Presence),
		presenceAt:       make(map[string]time.Time),
		sessionAt:        make(map[string]time.Time),
		voiceRx:          make(map[string]*voiceAssembly),
		voiceAcks:        make(map[[16]byte]chan voiceAckPacket),
	}
	n.netplay = newNetplayTunnel(n)

	if cfg.EnableMulticast {
		rxAll := regexp.MustCompile(".*")
		mcast, merr := multicast.New(c, silentLog,
			multicast.MulticastInterface{
				Regex:  rxAll,
				Beacon: true,
				Listen: true,
			},
		)
		if merr == nil {
			n.mcast = mcast
		}
	}

	go n.readLoop()
	if cfg.EnableLANDiscovery {
		n.startLANDiscovery(ctx)
	}

	return n, nil
}

// Close shuts down LAN discovery, multicast, active Netplay tunnels, and the Yggdrasil node.
func (n *Node) Close() error {
	if n == nil {
		return nil
	}
	n.cancel()
	if n.netplay != nil {
		n.netplay.Stop()
	}
	if n.mcast != nil {
		_ = n.mcast.Stop()
	}
	if n.coreNode != nil {
		n.coreNode.Stop()
	}
	return nil
}

// PublicKeyHex returns this handheld's hex-encoded Ed25519 public key.
func (n *Node) PublicKeyHex() string {
	return n.identity.PublicKeyHex
}

// YggIPv6 returns this handheld's derived 0200::/7 Yggdrasil IPv6 address.
func (n *Node) YggIPv6() string {
	return n.identity.YggIPv6
}

// PairingPIN returns the current 4-digit PIN displayed in Admin Setup for same-Wi-Fi pairing.
func (n *Node) PairingPIN() string {
	return n.pairingPIN
}

// UpdateProfile updates the advertised handheld name and pixel avatar.
func (n *Node) UpdateProfile(name, avatar string) {
	n.mu.Lock()
	if strings.TrimSpace(name) != "" {
		n.profileName = strings.TrimSpace(name)
	}
	if strings.TrimSpace(avatar) != "" {
		n.profileAvatar = strings.TrimSpace(avatar)
	}
	n.mu.Unlock()
}

// SetBroadcastLANName controls whether the device display name is broadcast in cleartext LAN beacons.
func (n *Node) SetBroadcastLANName(enabled bool) {
	n.mu.Lock()
	n.broadcastLANName = enabled
	n.mu.Unlock()
}

// SetAllowedPeers replaces the strict Ed25519 allowlist for incoming voice and Netplay traffic.
func (n *Node) SetAllowedPeers(pubKeys []string) {
	next := make(map[string]struct{}, len(pubKeys))
	for _, k := range pubKeys {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk != "" {
			next[nk] = struct{}{}
		}
	}
	n.mu.Lock()
	n.allowedPeers = next
	n.mu.Unlock()
	if n.netplay != nil {
		n.netplay.RevokeDisallowedPeers()
	}
}

// IsPeerAllowed reports whether the normalized Ed25519 public key hex is in the paired allowlist.
func (n *Node) IsPeerAllowed(pubHex string) bool {
	key := strings.ToLower(strings.TrimSpace(pubHex))
	if key == "" {
		return false
	}
	n.mu.RLock()
	_, ok := n.allowedPeers[key]
	n.mu.RUnlock()
	return ok
}

// SetGroupConfig updates whether the local Group Voice Channel is active and which paired keys belong to it.
func (n *Node) SetGroupConfig(enabled bool, memberKeys []string) {
	next := make(map[string]struct{}, len(memberKeys))
	for _, k := range memberKeys {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk != "" {
			next[nk] = struct{}{}
		}
	}
	n.mu.Lock()
	n.groupChatEnabled = enabled
	n.groupMembers = next
	n.mu.Unlock()
}

// IsGroupPeerAllowed reports whether group voice is enabled locally and pubHex is both paired and in the group allowlist.
func (n *Node) IsGroupPeerAllowed(pubHex string) bool {
	key := strings.ToLower(strings.TrimSpace(pubHex))
	if key == "" {
		return false
	}
	n.mu.RLock()
	enabled := n.groupChatEnabled
	_, paired := n.allowedPeers[key]
	_, inGroup := n.groupMembers[key]
	n.mu.RUnlock()
	return enabled && paired && inGroup
}

// ListenURI returns the bound Yggdrasil TCP listener URI (if any).
func (n *Node) ListenURI() string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.listenURI
}

// InviteLink returns this device's shareable questcall://pair/... link.
func (n *Node) InviteLink() string {
	n.mu.RLock()
	uri := n.listenURI
	n.mu.RUnlock()
	if uri != "" {
		if _, port, err := net.SplitHostPort(strings.TrimPrefix(uri, "tcp://")); err == nil {
			lanIP := DetectLANIP()
			if lanIP != "" && lanIP != "127.0.0.1" {
				return FormatInviteLink(n.identity.PublicKeyHex, fmt.Sprintf("tcp://%s:%s", lanIP, port))
			}
		}
	}
	return FormatInviteLink(n.identity.PublicKeyHex, "")
}

// Netplay returns the local RetroArch Netplay tunnel controller.
func (n *Node) Netplay() *NetplayTunnel {
	return n.netplay
}

// SetNetplayTargetAddr overrides the local target address (default 127.0.0.1:55435) used for remote Netplay dialing.
func (n *Node) SetNetplayTargetAddr(addr string) {
	n.mu.Lock()
	n.netplayTarget = addr
	n.mu.Unlock()
}

func (n *Node) netplayTargetAddr() string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.netplayTarget
}

// AddPeerURI dynamically connects Yggdrasil to an additional peer URI.
func (n *Node) AddPeerURI(rawURI string) error {
	rawURI = strings.TrimSpace(rawURI)
	if rawURI == "" {
		return nil
	}
	u, err := url.Parse(rawURI)
	if err != nil {
		return err
	}
	if err := n.coreNode.AddPeer(u, ""); err != nil && err != core.ErrLinkAlreadyConfigured {
		return err
	}
	return nil
}

// PingPeer sends a presence ping packet to pubHex over the Yggdrasil mesh.
func (n *Node) PingPeer(pubHex string) error {
	pub, err := ParsePublicKeyHex(pubHex)
	if err != nil {
		return err
	}
	n.mu.RLock()
	name := n.profileName
	avatar := n.profileAvatar
	_, isLAN := n.nearby[strings.ToLower(strings.TrimSpace(pubHex))]
	n.mu.RUnlock()

	pkt := encodePresence(presencePacket{
		TimestampMs: time.Now().UnixMilli(),
		Name:        name,
		Avatar:      avatar,
		IsLAN:       isLAN,
	})
	return n.sendPacket(pub, msgPresencePing, pkt)
}

// PeerPresence reports whether a paired handheld is reachable on LAN, Mesh, or Offline.
func (n *Node) PeerPresence(pubHex string) Presence {
	key := strings.ToLower(strings.TrimSpace(pubHex))
	if key == "" {
		return PresenceOffline
	}

	now := time.Now()
	n.mu.RLock()
	if nb, ok := n.nearby[key]; ok && now.Sub(nb.LastSeen) <= lanPeerTTL {
		n.mu.RUnlock()
		return PresenceLAN
	}
	st := n.presence[key]
	seenAt := n.presenceAt[key]
	n.mu.RUnlock()

	if st != "" && st != PresenceOffline && now.Sub(seenAt) <= 15*time.Second {
		return st
	}

	// Check directly connected Yggdrasil link peers.
	for _, p := range n.coreNode.GetPeers() {
		if !p.Up || len(p.Key) != ed25519.PublicKeySize {
			continue
		}
		if hex.EncodeToString(p.Key) == key {
			if isPrivateOrLinkLocalURI(p.URI) {
				return PresenceLAN
			}
			return PresenceMesh
		}
	}
	return PresenceOffline
}

// ensureSession waits briefly for an encrypted Yggdrasil E2E session (pong) before bulk streaming.
func (n *Node) ensureSession(ctx context.Context, pubHex string) error {
	key := strings.ToLower(strings.TrimSpace(pubHex))
	deadline := time.Now().Add(4 * time.Second)
	for {
		n.mu.RLock()
		at := n.sessionAt[key]
		n.mu.RUnlock()
		if !at.IsZero() && time.Since(at) < 15*time.Second {
			return nil
		}
		_ = n.PingPeer(key)
		if time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// SendVoice transmits a 1-to-1 voice file directly over the encrypted Yggdrasil stream and waits for ACK.
func (n *Node) SendVoice(ctx context.Context, pubHex, filePath string, durationSec int) error {
	return n.sendVoice(ctx, pubHex, filePath, durationSec, false)
}

// SendGroupVoice transmits a group-channel voice file directly over Yggdrasil to an authorized group peer.
func (n *Node) SendGroupVoice(ctx context.Context, pubHex, filePath string, durationSec int) error {
	if !n.IsGroupPeerAllowed(pubHex) {
		return fmt.Errorf("group peer %s is not authorized", strings.ToLower(strings.TrimSpace(pubHex)))
	}
	return n.sendVoice(ctx, pubHex, filePath, durationSec, true)
}

// SendGroupVoiceFanout delivers a voice clip directly over Yggdrasil to each authorized group member concurrently,
// returning any per-member delivery errors keyed by normalized public key.
func (n *Node) SendGroupVoiceFanout(ctx context.Context, memberPubKeys []string, filePath string, durationSec int) map[string]error {
	seen := make(map[string]struct{}, len(memberPubKeys))
	targets := make([]string, 0, len(memberPubKeys))
	for _, k := range memberPubKeys {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk == "" {
			continue
		}
		if _, ok := seen[nk]; ok {
			continue
		}
		seen[nk] = struct{}{}
		targets = append(targets, nk)
	}
	errs := make(map[string]error)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, peerKey := range targets {
		wg.Add(1)
		go func(pk string) {
			defer wg.Done()
			if err := n.SendGroupVoice(ctx, pk, filePath, durationSec); err != nil {
				mu.Lock()
				errs[pk] = err
				mu.Unlock()
			}
		}(peerKey)
	}
	wg.Wait()
	return errs
}

func (n *Node) sendVoice(ctx context.Context, pubHex, filePath string, durationSec int, isGroup bool) error {
	pub, err := ParsePublicKeyHex(pubHex)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("read voice file: %w", err)
	}
	if len(data) == 0 {
		return fmt.Errorf("voice file %q is empty", filePath)
	}
	if err := n.ensureSession(ctx, pubHex); err != nil {
		return err
	}

	var tid [16]byte
	if _, err := rand.Read(tid[:]); err != nil {
		return err
	}
	totalChunks := uint32((len(data) + voiceChunkSize - 1) / voiceChunkSize)
	ext := filepath.Ext(filePath)
	if ext == "" {
		ext = ".wav"
	}

	ackCh := make(chan voiceAckPacket, 1)
	n.mu.Lock()
	n.voiceAcks[tid] = ackCh
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.voiceAcks, tid)
		n.mu.Unlock()
	}()

	startPkt := encodeVoiceStart(voiceStartPacket{
		TransferID:  tid,
		TotalSize:   uint32(len(data)),
		TotalChunks: totalChunks,
		DurationSec: uint16(durationSec),
		Ext:         ext,
		IsGroup:     isGroup,
	})
	if err := n.sendPacket(pub, msgVoiceStart, startPkt); err != nil {
		return fmt.Errorf("send voice start: %w", err)
	}

	for idx := uint32(0); idx < totalChunks; idx++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		off := int(idx) * voiceChunkSize
		end := off + voiceChunkSize
		if end > len(data) {
			end = len(data)
		}
		pkt := encodeVoiceChunk(voiceChunkPacket{
			TransferID: tid,
			ChunkIndex: idx,
			Data:       data[off:end],
		})
		if err := n.sendPacket(pub, msgVoiceChunk, pkt); err != nil {
			return fmt.Errorf("send voice chunk %d: %w", idx, err)
		}
	}

	endPkt := encodeVoiceEnd(voiceEndPacket{
		TransferID: tid,
		SHA256:     sha256.Sum256(data),
	})
	if err := n.sendPacket(pub, msgVoiceEnd, endPkt); err != nil {
		return fmt.Errorf("send voice end: %w", err)
	}

	waitTimer := time.NewTimer(8 * time.Second)
	defer waitTimer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case ack := <-ackCh:
		if !ack.OK {
			return fmt.Errorf("peer rejected voice clip: %s", ack.ErrMsg)
		}
		return nil
	case <-waitTimer.C:
		return fmt.Errorf("timed out waiting for peer voice ack")
	}
}

func (n *Node) sendPacket(pub ed25519.PublicKey, msgType byte, payload []byte) error {
	if n == nil || n.coreNode == nil {
		return fmt.Errorf("mesh node not initialized")
	}
	frame := encodeFrame(msgType, payload)
	_, err := n.coreNode.WriteTo(frame, iwt.Addr(pub))
	return err
}

func (n *Node) readLoop() {
	buf := make([]byte, 65536)
	for n.ctx.Err() == nil {
		nr, from, err := n.coreNode.ReadFrom(buf)
		if err != nil {
			return
		}
		addr, ok := from.(iwt.Addr)
		if !ok || len(addr) != ed25519.PublicKeySize {
			continue
		}
		msgType, payload, ferr := decodeFrame(buf[:nr])
		if ferr != nil {
			continue
		}
		fromPub := ed25519.PublicKey(append([]byte(nil), addr...))
		fromHex := hex.EncodeToString(fromPub)
		cp := append([]byte(nil), payload...)
		n.handlePacket(fromPub, fromHex, msgType, cp)
	}
}

func (n *Node) handlePacket(fromPub ed25519.PublicKey, fromHex string, msgType byte, payload []byte) {
	if !n.IsPeerAllowed(fromHex) {
		return
	}
	switch msgType {
	case msgPresencePing:
		p, err := decodePresence(payload)
		if err != nil {
			return
		}
		n.markPeerOnline(fromHex, p.IsLAN)
		n.mu.RLock()
		name := n.profileName
		avatar := n.profileAvatar
		n.mu.RUnlock()
		pong := encodePresence(presencePacket{
			TimestampMs: p.TimestampMs,
			Name:        name,
			Avatar:      avatar,
			IsLAN:       p.IsLAN,
		})
		_ = n.sendPacket(fromPub, msgPresencePong, pong)

	case msgPresencePong:
		p, err := decodePresence(payload)
		if err != nil {
			return
		}
		n.markPeerOnline(fromHex, p.IsLAN)

	case msgVoiceStart:
		st, err := decodeVoiceStart(payload)
		if err != nil {
			return
		}
		if st.IsGroup && !n.IsGroupPeerAllowed(fromHex) {
			_ = n.sendPacket(fromPub, msgVoiceAck, encodeVoiceAck(voiceAckPacket{
				TransferID: st.TransferID,
				OK:         false,
				ErrMsg:     "group voice not allowed",
			}))
			return
		}
		key := fmt.Sprintf("%s:%x", fromHex, st.TransferID)
		n.mu.Lock()
		n.voiceRx[key] = &voiceAssembly{
			start:     st,
			chunks:    make(map[uint32][]byte, st.TotalChunks),
			senderHex: fromHex,
			updatedAt: time.Now(),
		}
		n.mu.Unlock()

	case msgVoiceChunk:
		ch, err := decodeVoiceChunk(payload)
		if err != nil {
			return
		}
		key := fmt.Sprintf("%s:%x", fromHex, ch.TransferID)
		n.mu.Lock()
		if asm := n.voiceRx[key]; asm != nil {
			asm.chunks[ch.ChunkIndex] = ch.Data
			asm.updatedAt = time.Now()
		}
		n.mu.Unlock()

	case msgVoiceEnd:
		end, err := decodeVoiceEnd(payload)
		if err != nil {
			return
		}
		n.completeVoiceTransfer(fromPub, fromHex, end)

	case msgVoiceAck:
		ack, err := decodeVoiceAck(payload)
		if err != nil {
			return
		}
		n.mu.RLock()
		ch := n.voiceAcks[ack.TransferID]
		n.mu.RUnlock()
		if ch != nil {
			select {
			case ch <- ack:
			default:
			}
		}

	case msgNetplayOpen, msgNetplayTCPData, msgNetplayTCPClose, msgNetplayUDPData:
		if n.netplay != nil {
			n.netplay.handleIncoming(fromPub, fromHex, msgType, payload)
		}
	}
}

func (n *Node) markPeerOnline(pubHex string, lanHint bool) {
	status := PresenceMesh
	if lanHint {
		status = PresenceLAN
	} else if _, ok := n.nearby[pubHex]; ok {
		status = PresenceLAN
	}
	n.mu.Lock()
	prev := n.presence[pubHex]
	if prev == PresenceLAN {
		status = PresenceLAN
	}
	changed := prev != status
	n.presence[pubHex] = status
	n.presenceAt[pubHex] = time.Now()
	n.sessionAt[pubHex] = time.Now()
	n.mu.Unlock()

	if changed && n.cfg.OnPresenceChange != nil {
		n.cfg.OnPresenceChange(pubHex, status)
	}
}

func (n *Node) completeVoiceTransfer(fromPub ed25519.PublicKey, fromHex string, end voiceEndPacket) {
	key := fmt.Sprintf("%s:%x", fromHex, end.TransferID)
	n.mu.Lock()
	asm := n.voiceRx[key]
	delete(n.voiceRx, key)
	n.mu.Unlock()

	sendAck := func(ok bool, msg string) {
		_ = n.sendPacket(fromPub, msgVoiceAck, encodeVoiceAck(voiceAckPacket{
			TransferID: end.TransferID,
			OK:         ok,
			ErrMsg:     msg,
		}))
	}
	if asm == nil {
		sendAck(false, "missing transfer start")
		return
	}
	if asm.start.IsGroup && !n.IsGroupPeerAllowed(fromHex) {
		sendAck(false, "group voice not allowed")
		return
	}

	var buf bytes.Buffer
	for idx := uint32(0); idx < asm.start.TotalChunks; idx++ {
		part, ok := asm.chunks[idx]
		if !ok {
			sendAck(false, fmt.Sprintf("missing chunk %d", idx))
			return
		}
		buf.Write(part)
	}
	data := buf.Bytes()
	if uint32(len(data)) != asm.start.TotalSize {
		sendAck(false, "size mismatch")
		return
	}
	if sha256.Sum256(data) != end.SHA256 {
		sendAck(false, "checksum mismatch")
		return
	}

	inboxDir := n.cfg.InboxDir
	if inboxDir == "" {
		inboxDir = os.TempDir()
	}
	if err := os.MkdirAll(inboxDir, 0o700); err != nil {
		sendAck(false, err.Error())
		return
	}
	ext := asm.start.Ext
	if !strings.HasPrefix(ext, ".") || len(ext) > 8 {
		ext = ".wav"
	}
	dest := filepath.Join(inboxDir, fmt.Sprintf("p2p-%s-%d%s", fromHex[:8], time.Now().UnixNano(), ext))
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		sendAck(false, err.Error())
		return
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		sendAck(false, err.Error())
		return
	}

	sendAck(true, "")
	if n.cfg.OnVoiceReceived != nil {
		dur := int(asm.start.DurationSec)
		if dur < 1 {
			dur = 1
		}
		n.cfg.OnVoiceReceived(IncomingVoice{
			SenderPubHex: fromHex,
			FilePath:     dest,
			DurationSec:  dur,
			ReceivedAt:   time.Now().UTC(),
			IsGroup:      asm.start.IsGroup,
		})
	}
}

func isPrivateOrLinkLocalURI(rawURI string) bool {
	u, err := url.Parse(rawURI)
	if err != nil {
		return false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback()
}

func generateFourDigitPIN() (string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	n := (int(b[0])<<8 | int(b[1])) % 10000
	return fmt.Sprintf("%04d", n), nil
}
