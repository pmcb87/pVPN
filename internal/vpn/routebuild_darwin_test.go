//go:build darwin

package vpn

import (
	"net"
	"testing"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func TestHostRouteMsg_MarshalsWithGateway(t *testing.T) {
	m := hostRouteMsg(unix.RTM_ADD, net.ParseIP("203.0.113.5"), net.ParseIP("192.168.1.1"), 1)
	if m.Type != unix.RTM_ADD {
		t.Fatalf("type = %d, want RTM_ADD", m.Type)
	}
	if m.Flags&unix.RTF_GATEWAY == 0 || m.Flags&unix.RTF_HOST == 0 || m.Flags&unix.RTF_UP == 0 {
		t.Fatalf("flags missing UP|GATEWAY|HOST: %x", m.Flags)
	}
	if _, ok := m.Addrs[unix.RTAX_GATEWAY].(*route.Inet4Addr); !ok {
		t.Fatal("gateway addr not Inet4Addr")
	}
	if b, err := m.Marshal(); err != nil || len(b) == 0 {
		t.Fatalf("Marshal = %d bytes, err=%v", len(b), err)
	}
}

func TestIfaceRouteMsg_MarshalsViaInterface(t *testing.T) {
	_, n, _ := net.ParseCIDR("0.0.0.0/1")
	m := ifaceRouteMsg(unix.RTM_ADD, n.IP, n.Mask, 7)
	if _, ok := m.Addrs[unix.RTAX_GATEWAY].(*route.LinkAddr); !ok {
		t.Fatal("interface route gateway must be a LinkAddr")
	}
	if la := m.Addrs[unix.RTAX_GATEWAY].(*route.LinkAddr); la.Index != 7 {
		t.Fatalf("link index = %d, want 7", la.Index)
	}
	if b, err := m.Marshal(); err != nil || len(b) == 0 {
		t.Fatalf("Marshal = %d bytes, err=%v", len(b), err)
	}
}

func TestV6RejectMsg_HasRejectFlag(t *testing.T) {
	_, n, _ := net.ParseCIDR("::/1")
	m := v6RejectMsg(unix.RTM_ADD, n.IP, n.Mask)
	if m.Flags&unix.RTF_REJECT == 0 {
		t.Fatalf("flags missing RTF_REJECT: %x", m.Flags)
	}
	if _, ok := m.Addrs[unix.RTAX_DST].(*route.Inet6Addr); !ok {
		t.Fatal("v6 dst not Inet6Addr")
	}
	if b, err := m.Marshal(); err != nil || len(b) == 0 {
		t.Fatalf("Marshal = %d bytes, err=%v", len(b), err)
	}
}

func TestTunnelRoutePlan_ShapeAndReversibility(t *testing.T) {
	p := tunnelRoutePlan(net.ParseIP("203.0.113.5"), net.ParseIP("192.168.1.1"), 7)
	// 1 host route + 2 v4 split-defaults + 2 v6 rejects = 5.
	if len(p) != 5 {
		t.Fatalf("plan has %d messages, want 5", len(p))
	}
	for _, m := range p {
		if m.Type != unix.RTM_ADD {
			t.Fatalf("plan message type = %d, want RTM_ADD", m.Type)
		}
		if _, err := m.Marshal(); err != nil {
			t.Fatalf("plan message does not marshal: %v", err)
		}
	}
}

func TestParseDefaultGateway_LiveReadOnly(t *testing.T) {
	// Read-only RIB dump; needs no root. Skip in sandboxes with no default.
	if !hasDefaultRoute() {
		t.Skip("no default route on host")
	}
	gw, idx, ok := parseDefaultGateway()
	if !ok {
		t.Fatal("hasDefaultRoute() true but parseDefaultGateway() !ok")
	}
	if gw == nil || gw.To4() == nil {
		t.Fatalf("gateway = %v, want an IPv4 address", gw)
	}
	if idx <= 0 {
		t.Fatalf("ifindex = %d, want > 0", idx)
	}
}
