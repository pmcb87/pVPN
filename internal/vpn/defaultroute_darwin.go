//go:build darwin

package vpn

import (
	"context"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// WaitForDefaultRoute polls until an IPv4 default gateway is present in the
// BSD routing table, meaning the underlying network (WiFi/ethernet) is up. It
// returns as soon as the route appears (checked every 500ms), so it is NOT a
// static timer — timeout only bounds the worst case. Returns true if the route
// was present within the timeout, false if the timeout or ctx elapsed first.
// Exported so the daemon's manual connect path can wait for the network exactly
// like the reconnect loop does, rather than firing a cert request into a dead
// route and spamming "network is unreachable".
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

// hasDefaultRoute dumps the kernel routing table (sysctl NET_RT_DUMP) and
// reports whether it holds an IPv4 default route (destination 0.0.0.0) that is
// up and has a gateway. This is a lightweight read — no traffic is sent.
func hasDefaultRoute() bool {
	rib, err := route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
	if err != nil {
		return false
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		rm, ok := m.(*route.RouteMessage)
		if !ok {
			continue
		}
		if rm.Flags&unix.RTF_UP == 0 || rm.Flags&unix.RTF_GATEWAY == 0 {
			continue
		}
		if len(rm.Addrs) == 0 {
			continue
		}
		// RTAX_DST is index 0. A default route's destination is the zero
		// address. Interface-scoped defaults (RTF_IFSCOPE) also count: the
		// connect gate only needs to know the network is up.
		if a, ok := rm.Addrs[0].(*route.Inet4Addr); ok && a.IP == [4]byte{} {
			return true
		}
	}
	return false
}
