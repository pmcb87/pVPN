package vpn

import (
	"net/netip"
	"testing"

	"golang.zx2c4.com/wireguard/tun/netstack"
)

// newTestNetstack builds a single bare netstack assigned 10.2.0.2 and returns
// its *netstack.Net. The tun device is closed via t.Cleanup. A listener bind on
// an assigned address does not require a live peer/handshake, so no WireGuard
// device is needed here.
func newTestNetstack(t *testing.T) *netstack.Net {
	t.Helper()
	tun, nn, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("10.2.0.2")}, nil, 1420)
	if err != nil {
		t.Fatalf("create netstack: %v", err)
	}
	t.Cleanup(func() { _ = tun.Close() })
	return nn
}

// TestNsListener_BindsTCPAndUDP proves nsListener binds both TCP and UDP on the
// requested port, bound to the tunnel's own IPv4 address.
func TestNsListener_BindsTCPAndUDP(t *testing.T) {
	nn := newTestNetstack(t)
	l := nsListener{n: nn, localV4: netip.MustParseAddr("10.2.0.2")}

	ln, err := l.ListenTCP(12345)
	if err != nil {
		t.Fatalf("ListenTCP: %v", err)
	}
	defer func() { _ = ln.Close() }()
	if ap, err := netip.ParseAddrPort(ln.Addr().String()); err != nil {
		t.Fatalf("parse tcp addr %q: %v", ln.Addr().String(), err)
	} else if ap.Port() != 12345 {
		t.Fatalf("tcp listen port = %d, want 12345", ap.Port())
	}

	pc, err := l.ListenUDP(12345)
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = pc.Close() }()
	if ap, err := netip.ParseAddrPort(pc.LocalAddr().String()); err != nil {
		t.Fatalf("parse udp addr %q: %v", pc.LocalAddr().String(), err)
	} else if ap.Port() != 12345 {
		t.Fatalf("udp listen port = %d, want 12345", ap.Port())
	}
}

// TestNsNATPMPDialer_ReturnsSocketAndGateway proves nsNATPMPDialer hands back a
// usable tunnel-side UDP socket and the NAT-PMP gateway address (10.2.0.1:5351).
func TestNsNATPMPDialer_ReturnsSocketAndGateway(t *testing.T) {
	nn := newTestNetstack(t)
	d := nsNATPMPDialer{n: nn, localV4: netip.MustParseAddr("10.2.0.2")}

	pc, gw, err := d.DialNATPMP()
	if err != nil {
		t.Fatalf("DialNATPMP: %v", err)
	}
	defer func() { _ = pc.Close() }()
	if pc == nil {
		t.Fatal("DialNATPMP returned nil PacketConn")
	}
	if gw == nil {
		t.Fatal("DialNATPMP returned nil gateway")
	}
	if got, want := gw.String(), "10.2.0.1:5351"; got != want {
		t.Fatalf("gateway = %q, want %q", got, want)
	}
}
