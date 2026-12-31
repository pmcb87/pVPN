//go:build darwin

package vpn

import (
	"errors"
	"fmt"
	"net"
	"sync"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// darwinRouter installs the macOS full-tunnel routing policy over an
// AF_ROUTE socket (spec §8.2). Unlike Linux it uses no fwmark policy
// routing: a /32 host route pins the Proton server to the physical gateway
// so the encrypted outer transport never loops back through the tunnel,
// and two split-default interface routes (0.0.0.0/1 + 128.0.0.0/1) capture
// all IPv4 egress at a longer prefix than the real default route — so they
// win without deleting it. Two IPv6 reject routes (::/1 + 8000::/1) stop
// any v6 leak (the tunnel is v4-only).
//
// Every route it adds is recorded in `added` so Down() can remove exactly
// what Up() installed (§8.2 step 6). RefreshLAN() implements the gateway
// follow of §8.2 step 5: on a network change it moves the server host
// route onto the new physical gateway.
type darwinRouter struct {
	// mu guards the mutable routing state below. RefreshLAN runs on the
	// network-change monitor goroutine and mutates added/hostRoute/oldGW while
	// Down (teardown) nils them and Up installs them — without this the three
	// race (a daemon crash on a net change during disconnect). Held across the
	// route-socket I/O in Up/Down/RefreshLAN so their route operations cannot
	// interleave; writeRoute touches none of these fields, so that is safe.
	mu        sync.Mutex
	onLog     func(string)
	serverIP  net.IP
	oldGW     net.IP
	oldGWIdx  int
	utunIdx   int
	hostRoute *route.RouteMessage   // current server /32 host route (tracked for gateway-follow)
	added     []*route.RouteMessage // every route installed, for exact teardown
}

func newRouter(onLog func(string)) Router { return &darwinRouter{onLog: onLog} }

var _ Router = (*darwinRouter)(nil)

func (r *darwinRouter) logf(format string, args ...any) {
	if r.onLog != nil {
		r.onLog(fmt.Sprintf(format, args...))
	}
}

// withType returns a shallow copy of m with a different RTM type. The Addrs
// slice is shared, which is safe: only Type changes and Marshal reads the
// addresses unchanged. Used to turn a recorded RTM_ADD into an RTM_DELETE.
func withType(m *route.RouteMessage, t int) *route.RouteMessage {
	c := *m
	c.Type = t
	return &c
}

// writeRoute marshals one route message and writes it to a fresh AF_ROUTE
// socket. Adding a route that already exists (EEXIST) and deleting one that
// is already gone (ESRCH) are treated as success so Up/Down are idempotent
// (e.g. after a partial crash the kernel may already have purged routes).
func (r *darwinRouter) writeRoute(m *route.RouteMessage) error {
	b, err := m.Marshal()
	if err != nil {
		return fmt.Errorf("marshal route message: %w", err)
	}
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)
	if err != nil {
		return fmt.Errorf("open route socket: %w", err)
	}
	defer unix.Close(fd)
	if _, err := unix.Write(fd, b); err != nil {
		if m.Type == unix.RTM_ADD && errors.Is(err, unix.EEXIST) {
			return nil
		}
		if m.Type == unix.RTM_DELETE && errors.Is(err, unix.ESRCH) {
			return nil
		}
		return fmt.Errorf("write route message (type %d): %w", m.Type, err)
	}
	return nil
}

// Up records the current IPv4 default gateway, then installs the
// full-tunnel plan from tunnelRoutePlan (server host route via the old
// gateway, the two v4 split-defaults out the utun, the two v6 rejects).
// Each successfully written message is appended to r.added so Down()
// removes precisely this set (spec §8.2).
func (r *darwinRouter) Up(tunnelIf string, serverIP net.IP) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	gw, idx, ok := parseDefaultGateway()
	if !ok {
		return fmt.Errorf("no IPv4 default route; network is down")
	}
	iface, err := net.InterfaceByName(tunnelIf)
	if err != nil {
		return fmt.Errorf("resolve tunnel interface %q: %w", tunnelIf, err)
	}
	r.serverIP = serverIP
	r.oldGW = gw
	r.oldGWIdx = idx
	r.utunIdx = iface.Index

	plan := tunnelRoutePlan(serverIP, gw, r.utunIdx)
	for _, m := range plan {
		if err := r.writeRoute(m); err != nil {
			// Roll back the routes already installed so a partially-applied
			// plan does not leak. doConnect stores the router in c.routes only
			// AFTER Up() returns nil, so on failure teardown never calls Down()
			// — without this, a reject route added before the failure (e.g.
			// `::/1 reject`) would blackhole half of IPv6 until reboot. Down()
			// deletes exactly r.added and is idempotent (ESRCH swallowed).
			// downLocked (not Down) because we already hold r.mu.
			_ = r.downLocked()
			return err
		}
		r.added = append(r.added, m)
		if m.Flags&unix.RTF_HOST != 0 {
			r.hostRoute = m
		}
	}
	r.logf("routes: installed full-tunnel plan (server %s via gw %s on ifindex %d, utun ifindex %d)",
		serverIP, gw, r.oldGWIdx, r.utunIdx)
	return nil
}

// Down removes exactly the routes Up installed by re-issuing each recorded
// message as RTM_DELETE (spec §8.2 step 6). ESRCH is swallowed, so routes
// the kernel already purged (e.g. the utun interface routes when the utun
// is torn down) are not treated as errors.
func (r *darwinRouter) Down() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.downLocked()
}

// downLocked is Down's body; the caller must hold r.mu. Up's rollback path
// calls it directly because it already holds the lock.
func (r *darwinRouter) downLocked() error {
	var firstErr error
	for _, m := range r.added {
		if err := r.writeRoute(withType(m, unix.RTM_DELETE)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	r.added = nil
	r.hostRoute = nil
	return firstErr
}

// RefreshLAN is the macOS gateway-follow (spec §6.2 / §8.2 step 5): after a
// network change it re-reads the default gateway and, if it moved, migrates
// the server /32 host route onto the new gateway (delete old, add new) so
// the encrypted transport keeps reaching the Proton server over the real
// NIC. The split-default and v6-reject routes point at the utun and do not
// depend on the physical gateway, so they are left untouched.
func (r *darwinRouter) RefreshLAN() {
	r.mu.Lock()
	defer r.mu.Unlock()

	gw, idx, ok := parseDefaultGateway()
	if !ok {
		return
	}
	if r.oldGW != nil && gw.Equal(r.oldGW) {
		return // gateway unchanged — nothing to move
	}
	if r.hostRoute == nil || r.serverIP == nil {
		return // no server host route installed yet
	}

	if err := r.writeRoute(withType(r.hostRoute, unix.RTM_DELETE)); err != nil {
		r.logf("routes: RefreshLAN failed to delete old server host route: %v", err)
	}
	nm := hostRouteMsg(unix.RTM_ADD, r.serverIP, gw, 0)
	if err := r.writeRoute(nm); err != nil {
		r.logf("routes: RefreshLAN failed to add server host route via new gateway %s: %v", gw, err)
		return
	}

	// Keep the recorded set in sync so Down() deletes the current host route.
	for i, m := range r.added {
		if m == r.hostRoute {
			r.added[i] = nm
			break
		}
	}
	r.hostRoute = nm
	r.oldGW = gw
	r.oldGWIdx = idx
	r.logf("routes: server host route moved to new gateway %s (ifindex %d)", gw, idx)
}
