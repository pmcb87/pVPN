//go:build darwin

package vpn

import (
	"net"
	"strings"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// routeView is the handful of fields classifyConflict needs about one
// route, so the decision is pure and testable without a live table.
type routeView struct {
	ifName    string
	dstZero   bool // destination is 0.0.0.0
	prefixLen int  // 0 or 1 => covers the default
}

// classifyConflict returns the name of a foreign utun interface that is
// carrying a default-covering route (another active VPN), or "" if none.
// Our own ownUtun is excluded (spec §8.6).
func classifyConflict(rs []routeView, ownUtun string) string {
	for _, r := range rs {
		if !strings.HasPrefix(r.ifName, "utun") || r.ifName == ownUtun {
			continue
		}
		if r.dstZero && (r.prefixLen == 0 || r.prefixLen == 1) {
			return r.ifName
		}
	}
	return ""
}

// conflictingUtun dumps the live routing table (read-only) and reports a
// foreign utun carrying a default-covering route, "" if none. ownUtun is
// the interface we are about to use ("" before it exists). Device-adjacent
// but root-free; the decision core (classifyConflict) is unit-tested.
func conflictingUtun(ownUtun string) string {
	rib, err := route.FetchRIB(unix.AF_INET, route.RIBTypeRoute, 0)
	if err != nil {
		return ""
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		return ""
	}
	var views []routeView
	for _, m := range msgs {
		rm, ok := m.(*route.RouteMessage)
		if !ok || rm.Flags&unix.RTF_UP == 0 || len(rm.Addrs) == 0 {
			continue
		}
		dst, ok := rm.Addrs[unix.RTAX_DST].(*route.Inet4Addr)
		if !ok {
			continue
		}
		iface, _ := net.InterfaceByIndex(rm.Index)
		name := ""
		if iface != nil {
			name = iface.Name
		}
		plen := 0
		if len(rm.Addrs) > unix.RTAX_NETMASK {
			if mask, ok := rm.Addrs[unix.RTAX_NETMASK].(*route.Inet4Addr); ok {
				ones, _ := net.IPMask(mask.IP[:]).Size()
				plen = ones
			}
		}
		views = append(views, routeView{ifName: name, dstZero: dst.IP == [4]byte{}, prefixLen: plen})
	}
	return classifyConflict(views, ownUtun)
}
