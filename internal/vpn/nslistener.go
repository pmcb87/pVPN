package vpn

import (
	"net"
	"net/netip"

	"golang.zx2c4.com/wireguard/tun/netstack"

	"github.com/YourDoritos/pvpn/internal/proxy"
)

// nsListener adapts a netstack *Net to proxy.NetListener, binding the tunnel's
// own IPv4 as the listen address (same rationale as nsDialer: gVisor resolves
// routes from the socket's bound source address, and 0.0.0.0 is not routable).
type nsListener struct {
	n       *netstack.Net
	localV4 netip.Addr
}

// ListenTCP binds a tunnel-side TCP listener on port. The returned
// *gonet.TCPListener satisfies net.Listener.
func (l nsListener) ListenTCP(port uint16) (net.Listener, error) {
	return l.n.ListenTCPAddrPort(netip.AddrPortFrom(l.localV4, port))
}

// ListenUDP binds a tunnel-side UDP socket on port. The returned *gonet.UDPConn
// satisfies net.PacketConn.
func (l nsListener) ListenUDP(port uint16) (net.PacketConn, error) {
	return l.n.ListenUDPAddrPort(netip.AddrPortFrom(l.localV4, port))
}

// nsNATPMPDialer adapts a netstack *Net to natPMPDialer: a fresh tunnel-side UDP
// socket per exchange plus the gateway address (10.2.0.1:5351).
type nsNATPMPDialer struct {
	n       *netstack.Net
	localV4 netip.Addr
}

// DialNATPMP returns a fresh tunnel-side UDP socket bound to an ephemeral port
// on the tunnel's own IPv4, plus the NAT-PMP gateway address. The source is
// bound to the tunnel address (not 0.0.0.0) for the same reason as nsDialer.
func (d nsNATPMPDialer) DialNATPMP() (net.PacketConn, net.Addr, error) {
	pc, err := d.n.ListenUDPAddrPort(netip.AddrPortFrom(d.localV4, 0))
	if err != nil {
		return nil, nil, err
	}
	return pc, &net.UDPAddr{IP: net.ParseIP(natPMPGateway), Port: 5351}, nil
}

var (
	_ proxy.NetListener = nsListener{}
	_ natPMPDialer      = nsNATPMPDialer{}
)
