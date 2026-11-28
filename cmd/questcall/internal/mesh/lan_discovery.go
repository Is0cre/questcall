package mesh

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/ipv4"
)

const (
	defaultLANBeaconPort = 55436
	lanMulticastGroup    = "239.255.77.77"
	lanPeerTTL           = 15 * time.Second
)

// NearbyPeer describes a QuestCall handheld discovered on the local Wi-Fi network.
type NearbyPeer struct {
	Name      string    `json:"name"`
	Avatar    string    `json:"avatar,omitempty"`
	PublicKey string    `json:"public_key"`
	YggIPv6   string    `json:"ygg_ipv6"`
	LANIP     string    `json:"lan_ip"`
	WebPort   int       `json:"web_port"`
	YggPort   int       `json:"ygg_port"`
	LastSeen  time.Time `json:"last_seen"`
}

// PeerURI returns the tcp:// URI to peer directly over LAN when YggPort > 0.
func (p NearbyPeer) PeerURI() string {
	if p.LANIP == "" || p.YggPort <= 0 {
		return ""
	}
	return fmt.Sprintf("tcp://%s:%d", p.LANIP, p.YggPort)
}

type lanBeaconPayload struct {
	App       string `json:"app"`
	Name      string `json:"name"`
	Avatar    string `json:"avatar,omitempty"`
	PublicKey string `json:"public_key"`
	YggIPv6   string `json:"ygg_ipv6"`
	LANIP     string `json:"lan_ip"`
	WebPort   int    `json:"web_port"`
	YggPort   int    `json:"ygg_port"`
}

// ParseLANBeacon parses and validates a JSON discovery beacon packet.
func ParseLANBeacon(raw []byte, remoteIP string) (NearbyPeer, error) {
	var b lanBeaconPayload
	if err := json.Unmarshal(raw, &b); err != nil {
		return NearbyPeer{}, err
	}
	if b.App != "questcall" || strings.TrimSpace(b.PublicKey) == "" {
		return NearbyPeer{}, fmt.Errorf("not a questcall beacon")
	}
	if _, err := ParsePublicKeyHex(b.PublicKey); err != nil {
		return NearbyPeer{}, err
	}
	ip := strings.TrimSpace(b.LANIP)
	if ip == "" {
		ip = remoteIP
	}
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = "QuestCall"
	}
	return NearbyPeer{
		Name:      name,
		Avatar:    b.Avatar,
		PublicKey: strings.ToLower(strings.TrimSpace(b.PublicKey)),
		YggIPv6:   b.YggIPv6,
		LANIP:     ip,
		WebPort:   b.WebPort,
		YggPort:   b.YggPort,
		LastSeen:  time.Now(),
	}, nil
}

// DetectLANIP returns the preferred non-loopback IPv4 address for LAN websetup QR URLs.
func DetectLANIP() string {
	// Fast route hint without transmitting packets.
	if conn, err := net.DialTimeout("udp4", "1.1.1.1:80", 100*time.Millisecond); err == nil {
		local := conn.LocalAddr().(*net.UDPAddr).IP.To4()
		_ = conn.Close()
		if local != nil && !local.IsLoopback() {
			return local.String()
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 != nil && !v4.IsLoopback() && !v4.IsLinkLocalUnicast() {
				return v4.String()
			}
		}
	}
	return "127.0.0.1"
}

func (n *Node) startLANDiscovery(ctx context.Context) {
	port := n.cfg.LANDiscoveryPort
	if port <= 0 {
		port = defaultLANBeaconPort
	}

	lc := net.ListenConfig{Control: reusePortControl}
	conn, err := lc.ListenPacket(ctx, "udp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return
	}

	pconn := ipv4.NewPacketConn(conn)
	_ = pconn.SetMulticastLoopback(true)
	_ = pconn.SetMulticastTTL(2)
	mcastGroupAddr := &net.UDPAddr{IP: net.ParseIP(lanMulticastGroup)}
	if ifaces, ifErr := net.Interfaces(); ifErr == nil {
		for i := range ifaces {
			iface := &ifaces[i]
			if (iface.Flags & net.FlagUp) == 0 {
				continue
			}
			if (iface.Flags&net.FlagMulticast) != 0 || (iface.Flags&net.FlagLoopback) != 0 {
				_ = pconn.JoinGroup(iface, mcastGroupAddr)
			}
		}
	}
	_ = pconn.JoinGroup(nil, mcastGroupAddr)

	go func() {
		<-ctx.Done()
		_ = pconn.Close()
		_ = conn.Close()
	}()

	go n.lanListenLoop(ctx, conn)
	go n.lanBroadcastLoop(ctx, conn, pconn, port)
}

func (n *Node) lanListenLoop(ctx context.Context, conn net.PacketConn) {
	buf := make([]byte, 2048)
	for ctx.Err() == nil {
		nr, addr, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		remoteIP := ""
		if uaddr, ok := addr.(*net.UDPAddr); ok && uaddr.IP != nil {
			remoteIP = uaddr.IP.String()
		}
		peer, err := ParseLANBeacon(buf[:nr], remoteIP)
		if err != nil || peer.PublicKey == n.identity.PublicKeyHex {
			continue
		}
		n.recordNearbyPeer(peer)
	}
}

func (n *Node) lanBroadcastLoop(ctx context.Context, conn net.PacketConn, pconn *ipv4.PacketConn, port int) {
	mcastDst := &net.UDPAddr{IP: net.ParseIP(lanMulticastGroup), Port: port}
	bcastDst := &net.UDPAddr{IP: net.IPv4bcast, Port: port}

	send := func() {
		lanIP := DetectLANIP()
		yggPort := 0
		if u := n.ListenURI(); u != "" {
			if _, p, err := net.SplitHostPort(strings.TrimPrefix(u, "tcp://")); err == nil {
				_, _ = fmt.Sscanf(p, "%d", &yggPort)
			}
		}
		n.mu.RLock()
		name := n.profileName
		avatar := n.profileAvatar
		broadcastName := n.broadcastLANName
		n.mu.RUnlock()
		if !broadcastName {
			tag := n.identity.PublicKeyHex
			if len(tag) > 4 {
				tag = tag[:4]
			}
			name = fmt.Sprintf("QuestCall-%s", strings.ToUpper(tag))
		}
		payload := lanBeaconPayload{
			App:       "questcall",
			Name:      name,
			Avatar:    avatar,
			PublicKey: n.identity.PublicKeyHex,
			YggIPv6:   n.identity.YggIPv6,
			LANIP:     lanIP,
			WebPort:   n.cfg.WebSetupPort,
			YggPort:   yggPort,
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}

		// Default route multicast + global broadcast
		_, _ = conn.WriteTo(raw, mcastDst)
		_, _ = conn.WriteTo(raw, bcastDst)

		// Per-interface multicast (including loopback for same-host discovery) and directed subnet broadcast.
		if ifaces, ifErr := net.Interfaces(); ifErr == nil {
			for i := range ifaces {
				iface := &ifaces[i]
				if (iface.Flags & net.FlagUp) == 0 {
					continue
				}
				if (iface.Flags&net.FlagMulticast) != 0 || (iface.Flags&net.FlagLoopback) != 0 {
					if err := pconn.SetMulticastInterface(iface); err == nil {
						_, _ = conn.WriteTo(raw, mcastDst)
					}
				}
				if (iface.Flags & net.FlagLoopback) != 0 {
					continue
				}
				addrs, err := iface.Addrs()
				if err != nil {
					continue
				}
				for _, addr := range addrs {
					ipNet, ok := addr.(*net.IPNet)
					if !ok {
						continue
					}
					if sb := directedBroadcastIP(ipNet); sb != nil {
						_, _ = conn.WriteTo(raw, &net.UDPAddr{IP: sb, Port: port})
					}
				}
			}
		}
	}

	send()
	time.AfterFunc(350*time.Millisecond, func() {
		if ctx.Err() == nil {
			send()
		}
	})
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

func directedBroadcastIP(ipNet *net.IPNet) net.IP {
	ip4 := ipNet.IP.To4()
	if ip4 == nil || len(ipNet.Mask) != net.IPv4len {
		return nil
	}
	bcast := make(net.IP, net.IPv4len)
	for i := 0; i < net.IPv4len; i++ {
		bcast[i] = ip4[i] | ^ipNet.Mask[i]
	}
	return bcast
}

func (n *Node) recordNearbyPeer(peer NearbyPeer) {
	n.mu.Lock()
	n.nearby[peer.PublicKey] = peer
	if prev := n.presence[peer.PublicKey]; prev != PresenceLAN {
		n.presence[peer.PublicKey] = PresenceLAN
		n.presenceAt[peer.PublicKey] = time.Now()
	} else {
		n.presenceAt[peer.PublicKey] = time.Now()
	}
	n.mu.Unlock()

	if uri := peer.PeerURI(); uri != "" {
		_ = n.AddPeerURI(uri)
	}
}

// NearbyPeers returns active QuestCall devices discovered on the local LAN within lanPeerTTL.
func (n *Node) NearbyPeers() []NearbyPeer {
	n.mu.Lock()
	defer n.mu.Unlock()

	now := time.Now()
	res := make([]NearbyPeer, 0, len(n.nearby))
	for k, p := range n.nearby {
		if now.Sub(p.LastSeen) > lanPeerTTL {
			delete(n.nearby, k)
			continue
		}
		res = append(res, p)
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].Name != res[j].Name {
			return res[i].Name < res[j].Name
		}
		return res[i].PublicKey < res[j].PublicKey
	})
	return res
}
