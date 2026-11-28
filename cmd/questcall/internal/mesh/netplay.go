package mesh

import (
	"crypto/ed25519"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultNetplayPort is RetroArch's standard Netplay port on localhost.
const DefaultNetplayPort = 55435

// NetplayStatus describes the active RetroArch local tunnel state.
type NetplayStatus struct {
	Active     bool
	PeerPubHex string
	PeerName   string
	ListenAddr string
	BytesTX    uint64
	BytesRX    uint64
}

// NetplayTunnel exposes a local TCP + UDP listener on 127.0.0.1:55435 (or custom port)
// and forwards RetroArch Netplay frames bidirectionally over encrypted Yggdrasil streams.
type NetplayTunnel struct {
	node *Node

	mu         sync.Mutex
	active     bool
	peerPubHex string
	peerPub    ed25519.PublicKey
	peerName   string
	listenAddr string
	tcpLn      net.Listener
	udpConn    *net.UDPConn
	nextConnID uint32
	conns          map[uint32]net.Conn
	udpClients     map[uint16]*net.UDPAddr
	remoteConns    map[uint32]net.Conn
	remoteConnPeer map[uint32]string
	remoteUDPs     map[string]*net.UDPConn
	bytesTX        atomic.Uint64
	bytesRX        atomic.Uint64
}

func newNetplayTunnel(node *Node) *NetplayTunnel {
	return &NetplayTunnel{
		node:           node,
		conns:          make(map[uint32]net.Conn),
		udpClients:     make(map[uint16]*net.UDPAddr),
		remoteConns:    make(map[uint32]net.Conn),
		remoteConnPeer: make(map[uint32]string),
		remoteUDPs:     make(map[string]*net.UDPConn),
	}
}

// Start binds local TCP and UDP listeners on listenAddr and tunnels traffic to targetPubHex.
func (nt *NetplayTunnel) Start(targetPubHex, targetName, listenAddr string) (string, error) {
	pub, err := ParsePublicKeyHex(targetPubHex)
	if err != nil {
		return "", err
	}
	if listenAddr == "" {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", DefaultNetplayPort)
	}

	nt.Stop()

	tcpLn, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return "", fmt.Errorf("netplay tcp listen %s: %w", listenAddr, err)
	}
	actualTCPAddr := tcpLn.Addr().(*net.TCPAddr)
	udpBindAddr := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: actualTCPAddr.Port}
	udpConn, err := net.ListenUDP("udp", udpBindAddr)
	if err != nil {
		_ = tcpLn.Close()
		return "", fmt.Errorf("netplay udp listen %s: %w", udpBindAddr.String(), err)
	}

	nt.mu.Lock()
	nt.active = true
	nt.peerPubHex = targetPubHex
	nt.peerPub = pub
	nt.peerName = targetName
	nt.listenAddr = tcpLn.Addr().String()
	nt.tcpLn = tcpLn
	nt.udpConn = udpConn
	nt.bytesTX.Store(0)
	nt.bytesRX.Store(0)
	nt.mu.Unlock()

	go nt.acceptLoop(tcpLn, pub)
	go nt.udpReadLoop(udpConn, pub)
	return tcpLn.Addr().String(), nil
}

// Stop tears down any active local Netplay listeners and connections.
func (nt *NetplayTunnel) Stop() {
	nt.mu.Lock()
	nt.stopLocked()
	nt.mu.Unlock()
}

func (nt *NetplayTunnel) stopLocked() {
	nt.active = false
	if nt.tcpLn != nil {
		_ = nt.tcpLn.Close()
		nt.tcpLn = nil
	}
	if nt.udpConn != nil {
		_ = nt.udpConn.Close()
		nt.udpConn = nil
	}
	for id, c := range nt.conns {
		_ = c.Close()
		delete(nt.conns, id)
	}
	for id, c := range nt.remoteConns {
		_ = c.Close()
		delete(nt.remoteConns, id)
		delete(nt.remoteConnPeer, id)
	}
	for k, c := range nt.remoteUDPs {
		_ = c.Close()
		delete(nt.remoteUDPs, k)
	}
	nt.udpClients = make(map[uint16]*net.UDPAddr)
	nt.peerPubHex = ""
	nt.peerPub = nil
	nt.peerName = ""
	nt.listenAddr = ""
}

// RevokeDisallowedPeers closes any active tunnel or remote connections whose peer is no longer allowed.
func (nt *NetplayTunnel) RevokeDisallowedPeers() {
	if nt == nil || nt.node == nil {
		return
	}
	nt.mu.Lock()
	defer nt.mu.Unlock()
	if nt.active && nt.peerPubHex != "" && !nt.node.IsPeerAllowed(nt.peerPubHex) {
		nt.stopLocked()
		return
	}
	for id, peerHex := range nt.remoteConnPeer {
		if !nt.node.IsPeerAllowed(peerHex) {
			if c := nt.remoteConns[id]; c != nil {
				_ = c.Close()
			}
			delete(nt.remoteConns, id)
			delete(nt.remoteConnPeer, id)
		}
	}
	for key, uc := range nt.remoteUDPs {
		peerHex := strings.SplitN(key, ":", 2)[0]
		if !nt.node.IsPeerAllowed(peerHex) {
			if uc != nil {
				_ = uc.Close()
			}
			delete(nt.remoteUDPs, key)
		}
	}
}

// Status returns a snapshot of the tunnel's current state.
func (nt *NetplayTunnel) Status() NetplayStatus {
	nt.mu.Lock()
	defer nt.mu.Unlock()
	return NetplayStatus{
		Active:     nt.active,
		PeerPubHex: nt.peerPubHex,
		PeerName:   nt.peerName,
		ListenAddr: nt.listenAddr,
		BytesTX:    nt.bytesTX.Load(),
		BytesRX:    nt.bytesRX.Load(),
	}
}

func (nt *NetplayTunnel) acceptLoop(ln net.Listener, peerPub ed25519.PublicKey) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		nt.mu.Lock()
		nt.nextConnID++
		id := nt.nextConnID
		nt.conns[id] = conn
		nt.mu.Unlock()

		_ = nt.node.sendPacket(peerPub, msgNetplayOpen, encodeConnFrame(id, nil))
		go nt.pumpLocalTCP(id, conn, peerPub)
	}
}

func (nt *NetplayTunnel) pumpLocalTCP(id uint32, conn net.Conn, peerPub ed25519.PublicKey) {
	defer func() {
		_ = conn.Close()
		nt.mu.Lock()
		delete(nt.conns, id)
		nt.mu.Unlock()
		_ = nt.node.sendPacket(peerPub, msgNetplayTCPClose, encodeConnFrame(id, nil))
	}()

	buf := make([]byte, 16*1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			nt.bytesTX.Add(uint64(n))
			_ = nt.node.sendPacket(peerPub, msgNetplayTCPData, encodeConnFrame(id, buf[:n]))
		}
		if err != nil {
			return
		}
	}
}

func (nt *NetplayTunnel) udpReadLoop(conn *net.UDPConn, peerPub ed25519.PublicKey) {
	buf := make([]byte, 4096)
	for {
		n, clientAddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n <= 0 || clientAddr == nil {
			continue
		}
		nt.mu.Lock()
		nt.udpClients[uint16(clientAddr.Port)] = clientAddr
		nt.mu.Unlock()
		nt.bytesTX.Add(uint64(n))
		_ = nt.node.sendPacket(peerPub, msgNetplayUDPData, encodeUDPFrame(uint16(clientAddr.Port), buf[:n]))
	}
}

func (nt *NetplayTunnel) handleIncoming(fromPub ed25519.PublicKey, fromHex string, msgType byte, payload []byte) {
	if nt.node == nil || !nt.node.IsPeerAllowed(fromHex) {
		return
	}
	switch msgType {
	case msgNetplayOpen:
		id, _, err := decodeConnFrame(payload)
		if err != nil {
			return
		}
		target := nt.node.netplayTargetAddr()
		rc, err := net.DialTimeout("tcp", target, 2*time.Second)
		if err != nil {
			_ = nt.node.sendPacket(fromPub, msgNetplayTCPClose, encodeConnFrame(id, nil))
			return
		}
		nt.mu.Lock()
		nt.remoteConns[id] = rc
		nt.remoteConnPeer[id] = fromHex
		nt.mu.Unlock()
		go nt.pumpRemoteTCP(id, rc, fromPub)

	case msgNetplayTCPData:
		id, data, err := decodeConnFrame(payload)
		if err != nil {
			return
		}
		nt.mu.Lock()
		c := nt.conns[id]
		if c == nil {
			c = nt.remoteConns[id]
		}
		nt.mu.Unlock()
		if c != nil && len(data) > 0 {
			nt.bytesRX.Add(uint64(len(data)))
			_, _ = c.Write(data)
		}

	case msgNetplayTCPClose:
		id, _, err := decodeConnFrame(payload)
		if err != nil {
			return
		}
		nt.mu.Lock()
		if c := nt.conns[id]; c != nil {
			_ = c.Close()
			delete(nt.conns, id)
		}
		if c := nt.remoteConns[id]; c != nil {
			_ = c.Close()
			delete(nt.remoteConns, id)
			delete(nt.remoteConnPeer, id)
		}
		nt.mu.Unlock()

	case msgNetplayUDPData:
		port, data, err := decodeUDPFrame(payload)
		if err != nil || len(data) == 0 {
			return
		}
		nt.mu.Lock()
		localUDP := nt.udpConn
		clientAddr := nt.udpClients[port]
		nt.mu.Unlock()

		// If we are hosting the local tunnel and have this client port tracked, deliver reply back to local client.
		if localUDP != nil && clientAddr != nil {
			nt.bytesRX.Add(uint64(len(data)))
			_, _ = localUDP.WriteToUDP(data, clientAddr)
			return
		}

		// Otherwise we are the remote peer receiving UDP packet -> forward to our local RetroArch target and relay replies.
		key := fmt.Sprintf("%s:%d", fromHex, port)
		nt.mu.Lock()
		uc := nt.remoteUDPs[key]
		nt.mu.Unlock()
		if uc == nil {
			raddr, rerr := net.ResolveUDPAddr("udp", nt.node.netplayTargetAddr())
			if rerr != nil {
				return
			}
			dialed, derr := net.DialUDP("udp", nil, raddr)
			if derr != nil {
				return
			}
			nt.mu.Lock()
			if existing := nt.remoteUDPs[key]; existing != nil {
				_ = dialed.Close()
				uc = existing
			} else {
				nt.remoteUDPs[key] = dialed
				uc = dialed
				go nt.pumpRemoteUDP(key, port, uc, fromPub)
			}
			nt.mu.Unlock()
		}
		nt.bytesRX.Add(uint64(len(data)))
		_, _ = uc.Write(data)
	}
}

func (nt *NetplayTunnel) pumpRemoteTCP(id uint32, conn net.Conn, fromPub ed25519.PublicKey) {
	defer func() {
		_ = conn.Close()
		nt.mu.Lock()
		delete(nt.remoteConns, id)
		delete(nt.remoteConnPeer, id)
		nt.mu.Unlock()
		_ = nt.node.sendPacket(fromPub, msgNetplayTCPClose, encodeConnFrame(id, nil))
	}()
	buf := make([]byte, 16*1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			_ = nt.node.sendPacket(fromPub, msgNetplayTCPData, encodeConnFrame(id, buf[:n]))
		}
		if err != nil {
			if err != io.EOF {
				return
			}
			return
		}
	}
}

func (nt *NetplayTunnel) pumpRemoteUDP(key string, port uint16, uc *net.UDPConn, fromPub ed25519.PublicKey) {
	defer func() {
		_ = uc.Close()
		nt.mu.Lock()
		delete(nt.remoteUDPs, key)
		nt.mu.Unlock()
	}()
	buf := make([]byte, 4096)
	for {
		_ = uc.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := uc.Read(buf)
		if n > 0 {
			_ = nt.node.sendPacket(fromPub, msgNetplayUDPData, encodeUDPFrame(port, buf[:n]))
		}
		if err != nil {
			return
		}
	}
}
