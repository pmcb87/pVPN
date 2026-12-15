//go:build darwin

package vpn

import (
	"net"
	"strings"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func to4(ip net.IP) [4]byte {
	var a [4]byte
	if v := ip.To4(); v != nil {
		copy(a[:], v)
	}
	return a
}

func to16(ip net.IP) [16]byte {
	var a [16]byte
	if v := ip.To16(); v != nil {
		copy(a[:], v)
	}
	return a
}

// hostRouteMsg builds a /32 host route to dst via the gateway gw on the
// physical interface (ifIndex). Used for the Proton server IP so the
// WireGuard/Stealth outer transport reaches the endpoint over the real
// NIC and not back through the tunnel (spec §8.2 step 2).
func hostRouteMsg(rtmType int, dst, gw net.IP, ifIndex int) *route.RouteMessage {
	addrs := make([]route.Addr, unix.RTAX_MAX)
	addrs[unix.RTAX_DST] = &route.Inet4Addr{IP: to4(dst)}
	addrs[unix.RTAX_GATEWAY] = &route.Inet4Addr{IP: to4(gw)}
	addrs[unix.RTAX_NETMASK] = &route.Inet4Addr{IP: [4]byte{255, 255, 255, 255}}
	return &route.RouteMessage{
		Version: unix.RTM_VERSION,
		Type:    rtmType,
		Flags:   unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_HOST | unix.RTF_STATIC,
		Index:   ifIndex,
		Seq:     1,
		Addrs:   addrs,
	}
}

// ifaceRouteMsg builds a route for dst/mask out the utun interface
// (gateway = the interface itself). Used for 0.0.0.0/1 and 128.0.0.0/1,
// which cover the whole v4 space at a longer prefix than the real default
// route, so they win without deleting it (spec §8.2 step 3).
func ifaceRouteMsg(rtmType int, dst net.IP, mask net.IPMask, ifIndex int) *route.RouteMessage {
	addrs := make([]route.Addr, unix.RTAX_MAX)
	addrs[unix.RTAX_DST] = &route.Inet4Addr{IP: to4(dst)}
	addrs[unix.RTAX_GATEWAY] = &route.LinkAddr{Index: ifIndex}
	addrs[unix.RTAX_NETMASK] = &route.Inet4Addr{IP: to4(net.IP(mask))}
	return &route.RouteMessage{
		Version: unix.RTM_VERSION,
		Type:    rtmType,
		Flags:   unix.RTF_UP | unix.RTF_STATIC,
		Index:   ifIndex,
		Seq:     1,
		Addrs:   addrs,
	}
}

// v6RejectMsg builds an IPv6 reject route for dst/mask so no IPv6 leaves
// outside the tunnel (the tunnel is v4-only; spec §8.2 step 4). ::/1 and
// 8000::/1 cover the whole v6 space at a longer prefix than ::/0.
//
// The gateway is the IPv6 loopback (::1) with RTF_GATEWAY|RTF_REJECT — the
// standard BSD blackhole-via-reject form. macOS rejects a reject route that
// carries no gateway with EINVAL ("invalid argument"), which is what broke
// the full-tunnel bring-up in the field; the ::1 gateway is never actually
// used because RTF_REJECT makes the kernel drop matching packets.
func v6RejectMsg(rtmType int, dst net.IP, mask net.IPMask) *route.RouteMessage {
	addrs := make([]route.Addr, unix.RTAX_MAX)
	addrs[unix.RTAX_DST] = &route.Inet6Addr{IP: to16(dst)}
	addrs[unix.RTAX_GATEWAY] = &route.Inet6Addr{IP: to16(net.IPv6loopback)}
	addrs[unix.RTAX_NETMASK] = &route.Inet6Addr{IP: to16(net.IP(mask))}
	return &route.RouteMessage{
		Version: unix.RTM_VERSION,
		Type:    rtmType,
		Flags:   unix.RTF_UP | unix.RTF_REJECT | unix.RTF_STATIC | unix.RTF_GATEWAY,
		Seq:     1,
		Addrs:   addrs,
	}
}

// tunnelRoutePlan returns the ordered RTM_ADD messages for a full-tunnel
// bring-up: the server host route via the old gateway, the two v4
// split-default interface routes, and the two v6 reject routes. Down()
// re-issues the same set with RTM_DELETE (see router_darwin.go).
func tunnelRoutePlan(serverIP, oldGW net.IP, utunIdx int) []*route.RouteMessage {
	v4 := func(cidr string) (net.IP, net.IPMask) { _, n, _ := net.ParseCIDR(cidr); return n.IP, n.Mask }
	v6 := v4
	d1, m1 := v4("0.0.0.0/1")
	d2, m2 := v4("128.0.0.0/1")
	d3, m3 := v6("::/1")
	d4, m4 := v6("8000::/1")
	return []*route.RouteMessage{
		hostRouteMsg(unix.RTM_ADD, serverIP, oldGW, 0),
		ifaceRouteMsg(unix.RTM_ADD, d1, m1, utunIdx),
		ifaceRouteMsg(unix.RTM_ADD, d2, m2, utunIdx),
		v6RejectMsg(unix.RTM_ADD, d3, m3),
		v6RejectMsg(unix.RTM_ADD, d4, m4),
	}
}

// isTunnelInterfaceName reports whether name is a VPN tunnel interface that
// must never be mistaken for the physical uplink. On macOS our WireGuard
// tunnel (and iCloud Private Relay, other VPNs) is a utunN device; the
// physical uplink is always enN / an equivalent. See parseDefaultGateway.
func isTunnelInterfaceName(name string) bool {
	return strings.HasPrefix(name, "utun")
}

// isTunnelIfindex resolves ifindex to an interface and reports whether it is a
// tunnel device. An unresolvable index is treated as not-a-tunnel (fail open:
// better to consider a route than to wrongly discard the only default).
func isTunnelIfindex(idx int) bool {
	if idx <= 0 {
		return false
	}
	ifi, err := net.InterfaceByIndex(idx)
	if err != nil {
		return false
	}
	return isTunnelInterfaceName(ifi.Name)
}

// parseDefaultGateway dumps the routing table (read-only, no root) and returns
// the IPv4 *physical* default gateway and the ifindex it points out of. It is
// the companion of hasDefaultRoute (defaultroute_darwin.go) — same RIB walk,
// but it extracts RTAX_GATEWAY + the message Index.
//
// It deliberately skips any default route that egresses a tunnel interface
// (utunN). Once our own full tunnel is up it installs a `default via 10.2.0.1
// utunN`, and without this skip RefreshLAN's gateway-follow would read that as
// the new "physical" gateway and relocate the Proton server's /32 host route
// onto the tunnel — looping the encrypted WireGuard transport back into the
// tunnel so it can never reach the server. (The server host route must always
// pin to the real NIC; see hostRouteMsg and router_darwin.go RefreshLAN.)
func parseDefaultGateway() (gw net.IP, ifIndex int, ok bool) {
	rib, err := route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
	if err != nil {
		return nil, 0, false
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		return nil, 0, false
	}
	for _, m := range msgs {
		rm, isRoute := m.(*route.RouteMessage)
		if !isRoute {
			continue
		}
		if rm.Flags&unix.RTF_UP == 0 || rm.Flags&unix.RTF_GATEWAY == 0 {
			continue
		}
		if len(rm.Addrs) <= unix.RTAX_GATEWAY {
			continue
		}
		dst, dok := rm.Addrs[unix.RTAX_DST].(*route.Inet4Addr)
		if !dok || dst.IP != [4]byte{} {
			continue // not the default route
		}
		if isTunnelIfindex(rm.Index) {
			continue // never follow a default that egresses the VPN tunnel
		}
		if g, gok := rm.Addrs[unix.RTAX_GATEWAY].(*route.Inet4Addr); gok {
			return net.IPv4(g.IP[0], g.IP[1], g.IP[2], g.IP[3]), rm.Index, true
		}
	}
	return nil, 0, false
}
