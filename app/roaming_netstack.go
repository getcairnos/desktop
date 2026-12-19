package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	roamingNetstackNICID     tcpip.NICID = 1
	roamingNetstackMTU       uint32      = 1500
	roamingNetstackQueueSize             = 512
)

// RoamingNetstackConfig configures the pure-Go gVisor user-space TCP/IP stack for Cairn roaming.
type RoamingNetstackConfig struct {
	Engine       *RoamingAIGuardEngine
	FakeIPPool   *FakeIPPool
	DNSProxy     *RoamingDNSProxy
	SocketOwners *SocketOwnerCache
	Ingress      *RoamingIngressClient
	DirectDialer func(ctx context.Context, network, address string) (net.Conn, error)
	PhysIfaceIdx uint32
}

type trackedNetstackConn struct {
	conn net.Conn
	ep   tcpip.Endpoint
}

// RoamingNetstack bridges a Layer-3 TUN device (Wintun in production, channel.Endpoint in tests)
// into a gVisor user-space TCP/IP stack with 3-layer AI split-routing, FakeIP reverse lookup,
// 50ms process attribution, anti-loop direct dialer, and instant TCP RST Fail-Closed protection.
type RoamingNetstack struct {
	cfg    RoamingNetstackConfig
	ep     *channel.Endpoint
	stack  *stack.Stack
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	tunDev  RoamingTunDevice
	closed  bool
	connsMu sync.Mutex
	// localActiveConns tracks local-side gonet.TCPConn + tcpip.Endpoint handles for protected AI sessions
	// so ResetProtectedConnections() can immediately abort (TCP RST) both sides.
	localActiveConns map[uint64]trackedNetstackConn
	nextLocalConnID  uint64
}

// NewRoamingNetstack creates and initializes the gVisor netstack with TCP & UDP forwarders.
func NewRoamingNetstack(cfg RoamingNetstackConfig) (*RoamingNetstack, error) {
	if cfg.Engine == nil {
		return nil, errors.New("roaming netstack: engine is required")
	}
	if cfg.FakeIPPool == nil {
		cfg.FakeIPPool = NewFakeIPPool(DefaultFakeIPPoolCapacity, DefaultFakeIPTTL)
	}
	if cfg.SocketOwners == nil {
		cfg.SocketOwners = NewSocketOwnerCache(cfg.Engine, DefaultSocketOwnerCacheTTL)
	}
	if cfg.DirectDialer == nil {
		cfg.DirectDialer = NewPhysicalBoundDialer(cfg.PhysIfaceIdx, 8*time.Second).DialContext
	}

	s := stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{
			ipv4.NewProtocol,
		},
		TransportProtocols: []stack.TransportProtocolFactory{
			tcp.NewProtocol,
			udp.NewProtocol,
		},
	})

	ep := channel.New(roamingNetstackQueueSize, roamingNetstackMTU, "")
	if tcpipErr := s.CreateNIC(roamingNetstackNICID, ep); tcpipErr != nil {
		s.Close()
		return nil, fmt.Errorf("roaming netstack: CreateNIC failed: %v", tcpipErr)
	}

	// Enable promiscuous mode + spoofing so netstack intercepts arbitrary destination IPs
	// (including 198.18.0.0/15 FakeIPs and real public IPv4 destinations).
	if tcpipErr := s.SetPromiscuousMode(roamingNetstackNICID, true); tcpipErr != nil {
		s.Close()
		return nil, fmt.Errorf("roaming netstack: SetPromiscuousMode failed: %v", tcpipErr)
	}
	if tcpipErr := s.SetSpoofing(roamingNetstackNICID, true); tcpipErr != nil {
		s.Close()
		return nil, fmt.Errorf("roaming netstack: SetSpoofing failed: %v", tcpipErr)
	}

	// Default IPv4 route via NIC 1
	s.SetRouteTable([]tcpip.Route{
		{
			Destination: header.IPv4EmptySubnet,
			NIC:         roamingNetstackNICID,
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	ns := &RoamingNetstack{
		cfg:              cfg,
		ep:               ep,
		stack:            s,
		cancel:           cancel,
		localActiveConns: make(map[uint64]trackedNetstackConn, 64),
	}

	// TCP Forwarder: 3-layer split routing + instant TCP RST on Fail-Closed.
	tcpFwd := tcp.NewForwarder(s, 0, 2048, func(r *tcp.ForwarderRequest) {
		ns.handleTCPForward(ctx, r)
	})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)

	// UDP Forwarder: intercepts port 53 / FakeIP DNS into RoamingDNSProxy, routes other UDP.
	udpFwd := udp.NewForwarder(s, func(r *udp.ForwarderRequest) bool {
		return ns.handleUDPForward(ctx, r)
	})
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)

	return ns, nil
}

// Endpoint exposes the underlying gVisor channel.Endpoint for direct in-memory packet injection in tests.
func (n *RoamingNetstack) Endpoint() *channel.Endpoint {
	return n.ep
}

// AttachTunDevice pumps raw IPv4 packets bidirectionally between a Wintun (or mock) device and netstack.
func (n *RoamingNetstack) AttachTunDevice(dev RoamingTunDevice) error {
	if dev == nil {
		return errors.New("roaming netstack: nil tun device")
	}
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return errors.New("roaming netstack: already closed")
	}
	n.tunDev = dev
	n.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	n.mu.Lock()
	prevCancel := n.cancel
	n.cancel = func() {
		cancel()
		if prevCancel != nil {
			prevCancel()
		}
	}
	n.mu.Unlock()

	// TUN -> netstack pump
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		for {
			pkt, err := dev.ReadPacket(ctx)
			if err != nil {
				return
			}
			if len(pkt) < header.IPv4MinimumSize || (pkt[0]>>4) != 4 {
				continue
			}
			pb := stack.NewPacketBuffer(stack.PacketBufferOptions{
				Payload: buffer.MakeWithData(pkt),
			})
			n.ep.InjectInbound(header.IPv4ProtocolNumber, pb)
			pb.DecRef()
		}
	}()

	// netstack -> TUN pump
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		for {
			pb := n.ep.ReadContext(ctx)
			if pb == nil {
				return
			}
			view := pb.ToView()
			raw := view.AsSlice()
			_ = dev.WritePacket(raw)
			view.Release()
			pb.DecRef()
		}
	}()
	return nil
}

// ResetProtectedConnections immediately aborts (TCP RST) and closes all active protected AI
// TCP connections on both the local gVisor endpoint and remote ingress side.
func (n *RoamingNetstack) ResetProtectedConnections() int {
	n.connsMu.Lock()
	local := make([]trackedNetstackConn, 0, len(n.localActiveConns))
	for id, c := range n.localActiveConns {
		local = append(local, c)
		delete(n.localActiveConns, id)
	}
	n.connsMu.Unlock()

	for _, c := range local {
		if c.ep != nil {
			c.ep.Abort()
		}
		if c.conn != nil {
			_ = c.conn.Close()
		}
	}
	remoteClosed := 0
	if n.cfg.Ingress != nil {
		remoteClosed = n.cfg.Ingress.ResetActiveProtectedConns()
	}
	if len(local) > remoteClosed {
		return len(local)
	}
	return remoteClosed
}

// Close tears down the gVisor stack, stops TUN pumps, closes all active protected connections,
// and destroys the attached Wintun device (zero leftover TUN in LAN_GUARD).
func (n *RoamingNetstack) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil
	}
	n.closed = true
	cancel := n.cancel
	dev := n.tunDev
	n.tunDev = nil
	n.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	n.ResetProtectedConnections()
	if dev != nil {
		_ = dev.Close()
	}
	if n.ep != nil {
		n.ep.Close()
	}
	if n.stack != nil {
		n.stack.Close()
	}
	n.wg.Wait()
	return nil
}

func (n *RoamingNetstack) trackLocalConn(c net.Conn, ep tcpip.Endpoint) uint64 {
	n.connsMu.Lock()
	n.nextLocalConnID++
	id := n.nextLocalConnID
	n.localActiveConns[id] = trackedNetstackConn{conn: c, ep: ep}
	n.connsMu.Unlock()
	return id
}

func (n *RoamingNetstack) untrackLocalConn(id uint64) {
	n.connsMu.Lock()
	delete(n.localActiveConns, id)
	n.connsMu.Unlock()
}

func (n *RoamingNetstack) handleTCPForward(ctx context.Context, r *tcp.ForwarderRequest) {
	id := r.ID()
	srcIP := id.Remote.Addr().Unmap()
	dstIP := id.Local.Addr().Unmap()
	srcPort := id.Remote.Port()
	dstPort := id.Local.Port()

	dec, domain, owner := n.evaluateTuple("tcp", srcIP, dstIP, srcPort, dstPort)

	// Fail-Closed: immediately reply with TCP RST without completing the handshake!
	if dec.Action == RouteActionBlockFailClosed {
		r.Complete(true) // true => send TCP RST
		return
	}

	var wq waiter.Queue
	ep, tcpipErr := r.CreateEndpoint(&wq)
	if tcpipErr != nil {
		r.Complete(true)
		return
	}
	r.Complete(false)

	localConn := gonet.NewTCPConn(&wq, ep)

	targetHost := domain
	if targetHost == "" {
		targetHost = dstIP.String()
	}
	appID := dec.MatchedAppID
	if appID == "" {
		appID = owner.AppID
	}

	go func() {
		defer localConn.Close()

		var remoteConn net.Conn
		var dialErr error
		var localTrackID uint64

		switch dec.Action {
		case RouteActionHomeRouter:
			if n.cfg.Ingress == nil {
				// Never degrade to direct local! Send immediate TCP RST via ep.Abort().
				ep.Abort()
				return
			}
			localTrackID = n.trackLocalConn(localConn, ep)
			defer n.untrackLocalConn(localTrackID)

			dialCtx, cancel := context.WithTimeout(ctx, DefaultIngressDialTimeout)
			remoteConn, dialErr = n.cfg.Ingress.DialTarget(dialCtx, targetHost, int(dstPort), appID, "tcp")
			cancel()
			if dialErr != nil {
				// STRICT FAIL-CLOSED: never fall back to DirectDialer; send immediate TCP RST.
				ep.Abort()
				return
			}
		case RouteActionDirectLocal:
			directHost := dstIP.String()
			if n.cfg.FakeIPPool != nil && n.cfg.FakeIPPool.IsFakeIP(dstIP) {
				if domain == "" {
					// Unmapped FakeIP must NEVER leak to DirectDialer.
					ep.Abort()
					return
				}
				if n.cfg.DNSProxy == nil {
					ep.Abort()
					return
				}
				// Resolve real IPv4 directly via physical-NIC-bound upstream DNS (never system DNS -> 198.18.0.2).
				resCtx, resCancel := context.WithTimeout(ctx, 3*time.Second)
				realIP, resErr := n.cfg.DNSProxy.ResolveDirectIPv4(resCtx, domain)
				resCancel()
				if resErr != nil || !realIP.IsValid() || n.cfg.FakeIPPool.IsFakeIP(realIP) {
					ep.Abort()
					return
				}
				directHost = realIP.String()
			}
			dialCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			remoteConn, dialErr = n.cfg.DirectDialer(dialCtx, "tcp", net.JoinHostPort(directHost, fmt.Sprintf("%d", dstPort)))
			cancel()
			if dialErr != nil {
				ep.Abort()
				return
			}
		default:
			ep.Abort()
			return
		}
		defer remoteConn.Close()

		relayNetstackConns(localConn, remoteConn)
	}()
}

func (n *RoamingNetstack) evaluateTuple(proto string, srcIP, dstIP netip.Addr, srcPort, dstPort uint16) (RouteDecision, string, SocketOwnerInfo) {
	var domain string
	if n.cfg.FakeIPPool != nil && n.cfg.FakeIPPool.IsFakeIP(dstIP) {
		if d, ok := n.cfg.FakeIPPool.Lookup(dstIP); ok {
			domain = d
		}
	}

	var owner SocketOwnerInfo
	if n.cfg.SocketOwners != nil {
		if info, ok := n.cfg.SocketOwners.Lookup(proto, srcIP, srcPort); ok {
			owner = info
		}
	}

	req := RouteEvalRequest{
		ProcessName: owner.ExeName,
		ProcessPath: owner.ExePath,
		Domain:      domain,
		DestIP:      dstIP.String(),
		DestPort:    int(dstPort),
	}
	dec := n.cfg.Engine.EvaluateConnection(req)
	return dec, domain, owner
}

func (n *RoamingNetstack) handleUDPForward(ctx context.Context, r *udp.ForwarderRequest) bool {
	id := r.ID()
	srcIP := id.Remote.Addr().Unmap()
	dstIP := id.Local.Addr().Unmap()
	srcPort := id.Remote.Port()
	dstPort := id.Local.Port()

	// Intercept DNS queries (port 53 or 198.18.0.2) into RoamingDNSProxy.
	if n.cfg.DNSProxy != nil && (dstPort == 53 || dstIP == netip.MustParseAddr(FakeIPDNSAddr)) {
		var wq waiter.Queue
		ep, tcpipErr := r.CreateEndpoint(&wq)
		if tcpipErr != nil {
			return false
		}
		udpConn := gonet.NewUDPConn(&wq, ep)
		go func() {
			defer udpConn.Close()
			_ = udpConn.SetDeadline(time.Now().Add(5 * time.Second))
			buf := make([]byte, 4096)
			nr, err := udpConn.Read(buf)
			if err != nil || nr == 0 {
				return
			}
			resp, err := n.cfg.DNSProxy.HandlePacket(ctx, buf[:nr])
			if err != nil || len(resp) == 0 {
				return
			}
			_, _ = udpConn.Write(resp)
		}()
		return true
	}

	dec, domain, _ := n.evaluateTuple("udp", srcIP, dstIP, srcPort, dstPort)
	if dec.Action == RouteActionBlockFailClosed {
		// Drop silently in Fail-Closed mode
		return true
	}
	if dec.Action == RouteActionHomeRouter {
		// For Phase 2, UDP to protected AI domains (e.g. QUIC/443) is dropped so clients cleanly
		// fall back to TCP/TLS through Cairn Roaming Ingress without leaking QUIC over physical NIC.
		return true
	}

	// RouteActionDirectLocal: strictly block unmapped FakeIP and resolve mapped FakeIP via physical upstream DNS.
	directHost := dstIP.String()
	if n.cfg.FakeIPPool != nil && n.cfg.FakeIPPool.IsFakeIP(dstIP) {
		if domain == "" || n.cfg.DNSProxy == nil {
			return true
		}
		resCtx, resCancel := context.WithTimeout(ctx, 3*time.Second)
		realIP, resErr := n.cfg.DNSProxy.ResolveDirectIPv4(resCtx, domain)
		resCancel()
		if resErr != nil || !realIP.IsValid() || n.cfg.FakeIPPool.IsFakeIP(realIP) {
			return true
		}
		directHost = realIP.String()
	}

	var wq waiter.Queue
	ep, tcpipErr := r.CreateEndpoint(&wq)
	if tcpipErr != nil {
		return false
	}
	localUDP := gonet.NewUDPConn(&wq, ep)

	go func() {
		defer localUDP.Close()
		dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		remoteUDP, err := n.cfg.DirectDialer(dialCtx, "udp", net.JoinHostPort(directHost, fmt.Sprintf("%d", dstPort)))
		cancel()
		if err != nil {
			return
		}
		defer remoteUDP.Close()

		_ = localUDP.SetDeadline(time.Now().Add(30 * time.Second))
		_ = remoteUDP.SetDeadline(time.Now().Add(30 * time.Second))
		relayNetstackConns(localUDP, remoteUDP)
	}()
	return true
}

func relayNetstackConns(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(b, a)
		if cw, ok := b.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(a, b)
		if cw, ok := a.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
}
