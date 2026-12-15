package vpn

import (
	"context"
	"net"
	"net/netip"

	"golang.zx2c4.com/wireguard/tun/netstack"

	"github.com/YourDoritos/pvpn/internal/proxy"
)

// nsDialer adapts a netstack *Net to the proxy.Dialer interface. All proxied
// traffic is dialed through here, so nothing touches the host network.
type nsDialer struct {
	n *netstack.Net
	// localV4 is the tunnel's own IPv4 address (e.g. 10.2.0.2), used as the
	// source when binding tunnel-side UDP sockets.
	localV4 netip.Addr
}

// DialContext dials a TCP connection through the tunnel.
func (d nsDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d.n.DialContext(ctx, network, address)
}

// DialUDP returns an unconnected tunnel-side UDP socket bound to an ephemeral
// port on the tunnel's own IPv4 address, suitable for SOCKS5 UDP ASSOCIATE
// relaying via WriteTo/ReadFrom. The returned *gonet.UDPConn satisfies
// net.PacketConn.
//
// The socket is bound to the tunnel address (not the unspecified address):
// gVisor resolves the outbound route for an unconnected WriteTo using the
// socket's bound source address, and 0.0.0.0 is not a routable source, so
// binding to 0.0.0.0 makes every WriteTo fail with "no route to host".
func (d nsDialer) DialUDP() (net.PacketConn, error) {
	pc, err := d.n.ListenUDPAddrPort(netip.AddrPortFrom(d.localV4, 0))
	if err != nil {
		return nil, err
	}
	return pc, nil
}

// LookupHost resolves a hostname through the tunnel's DNS.
func (d nsDialer) LookupHost(ctx context.Context, host string) ([]string, error) {
	return d.n.LookupContextHost(ctx, host)
}

var _ proxy.Dialer = nsDialer{}
