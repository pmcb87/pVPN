//go:build linux

package vpn

import (
	"context"
	"net"
	"time"

	"github.com/vishvananda/netlink"
)

// WaitForDefaultRoute polls until a default gateway is present in the main
// routing table, meaning the underlying network (WiFi/ethernet) is back after
// suspend. It returns as soon as the route appears (checked every 500ms), so
// it is NOT a static timer — timeout only bounds the worst case. Returns true
// if the route came back within the timeout, false if the timeout or ctx
// elapsed first. Exported so the daemon's manual connect path can wait for the
// network exactly like the reconnect loop does, rather than firing a cert
// request into a dead route and spamming "network is unreachable".
func WaitForDefaultRoute(ctx context.Context, timeout time.Duration) bool {
	// Fast path: route is already up, don't wait for the first tick.
	if hasDefaultRoute() {
		return true
	}
	deadline := time.After(timeout)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline:
			return false
		case <-ticker.C:
			if hasDefaultRoute() {
				return true
			}
		}
	}
}

// hasDefaultRoute checks the main routing table (254) for a default route
// with a gateway. This is a lightweight netlink check — no traffic is sent.
func hasDefaultRoute() bool {
	// Filter to main table only — we don't want to match the VPN table's
	// default route which has no gateway.
	filter := &netlink.Route{Table: 254} // main table
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, filter, netlink.RT_FILTER_TABLE)
	if err != nil {
		return false
	}
	for _, r := range routes {
		// Default route: Dst is nil or 0.0.0.0/0, and has a gateway
		isDefault := r.Dst == nil || (r.Dst.IP.Equal(net.IPv4zero) && r.Dst.Mask != nil &&
			net.IP(r.Dst.Mask).Equal(net.IPv4zero))
		if isDefault && r.Gw != nil {
			return true
		}
	}
	return false
}
