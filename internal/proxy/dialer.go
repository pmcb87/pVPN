package proxy

import (
	"context"
	"net"
)

// Dialer dials through the VPN tunnel (netstack). All proxied traffic goes
// through here; nothing touches the host network.
type Dialer interface {
	// DialContext dials a TCP connection through the tunnel. address is
	// "host:port"; host may be an IP or a domain name (resolved tunnel-side).
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
	// DialUDP returns an unconnected tunnel-side UDP socket for SOCKS5 UDP
	// ASSOCIATE relaying (use WriteTo/ReadFrom to arbitrary tunnel destinations).
	DialUDP() (net.PacketConn, error)
	// LookupHost resolves a hostname through the tunnel's DNS.
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// DialerProvider returns the live Dialer, or nil when the tunnel is down.
// Proxy servers call it per request so they fail cleanly during reconnects.
type DialerProvider func() Dialer
