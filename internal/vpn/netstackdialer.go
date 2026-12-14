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
type nsDialer struct{ n *netstack.Net }

// DialContext dials a TCP connection through the tunnel.
func (d nsDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d.n.DialContext(ctx, network, address)
}

// DialUDP returns an unconnected tunnel-side UDP socket bound to an ephemeral
// port on the tunnel's IPv4 address family, suitable for SOCKS5 UDP ASSOCIATE
// relaying via WriteTo/ReadFrom. The returned *gonet.UDPConn satisfies
// net.PacketConn.
func (d nsDialer) DialUDP() (net.PacketConn, error) {
	pc, err := d.n.ListenUDPAddrPort(netip.AddrPortFrom(netip.IPv4Unspecified(), 0))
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
