//go:build darwin

package vpn

import (
	"net"
	"os/exec"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"

	"github.com/YourDoritos/pvpn/internal/network"
)

// ForceCleanup removes leftover macOS full-tunnel state so the host network is
// never left broken after a crash or an unclean stop. It runs at daemon start
// AND stop (daemon.go) and mirrors the Linux ForceCleanup (cleanup.go) — same
// safety-net intent, same fail-closed guard on the kill switch.
//
// It unconditionally removes the leftover pvpn split-default/v6-reject routes
// and the pvpn scutil keys. It flushes the pf kill-switch anchor ONLY when the
// kill-switch marker is ABSENT. If the marker is present the pf rules were just
// (or are about to be) re-applied by the daemon-start re-apply (spec §8.4), and
// tearing them down would reopen the exact leak window they exist to close — so
// they stay up (spec §8.6 / D11, fail closed). This is the darwin analogue of
// the Linux prebootStateExists() guard around the nftables table.
//
// Everything here is best-effort and idempotent: routes the kernel already
// purged (ESRCH) and scutil keys already gone are not errors, which is exactly
// the state after a hard kill where in-memory state is lost.
func ForceCleanup() {
	// 1. Remove the leftover full-tunnel routes (split-defaults + v6 rejects).
	removeLeftoverRoutes()

	// 2. Remove the pvpn scutil dynamic-store keys, restoring the prior
	//    resolver. On darwin DetectBackend is always the scutil backend and
	//    RevertDNS merely removes the keys (safe after a crash); the interface
	//    index is unused by it. Best-effort — ignore the error.
	if b, err := network.DetectBackend(); err == nil {
		_ = b.RevertDNS(0)
	}

	// 3. Flush the pf kill-switch anchor ONLY when the marker is absent
	//    (fail closed — see the function doc). With the marker present the
	//    rules must stay up, so the flush is skipped.
	if shouldFlushPFAnchor() {
		exec.Command("pfctl", "-a", pfAnchor, "-F", "all").Run()
	}
}

// CleanupIfNoTunnel is the hook the standalone TUI uses on Linux to decide
// whether the VPN is still alive before cleaning up. The standalone TUI is out
// of scope on macOS (spec §3), so there is no "is the tunnel still alive"
// check to make here — just run the full cleanup.
func CleanupIfNoTunnel() { ForceCleanup() }

// shouldFlushPFAnchor reports whether ForceCleanup may flush the pf kill-switch
// anchor. It returns true ONLY when the kill-switch marker is absent: a present
// marker means the rules must stay up (fail closed, spec §8.4/§8.6). Split out
// as a pure wrapper over killSwitchMarkerExists so the fail-closed decision —
// the easy-to-invert part of this task — is unit-tested without touching pf.
func shouldFlushPFAnchor() bool { return !killSwitchMarkerExists() }

// removeLeftoverRoutes deletes the four full-tunnel policy routes a prior
// session may have left behind: the two IPv4 split-defaults (0.0.0.0/1,
// 128.0.0.0/1) and the two IPv6 rejects (::/1, 8000::/1). These /1 prefixes are
// unique to pVPN — nothing else on a Mac installs them — so deleting by
// destination/mask is unambiguous. The kernel matches RTM_DELETE on
// destination + netmask alone, so the zero utun index in the split-default
// messages is irrelevant to the match, and routes the kernel already purged
// (ESRCH, e.g. when the utun was torn down with the process) are swallowed by
// writeRoute. The server /32 host route points at the physical gateway, not the
// utun; it cannot be identified without the (unpersisted) server IP and is
// harmless (it only pins one Proton IP to the real gateway), so it is left in
// place — the "simplest robust form" of spec §8.6.
//
// darwinRouter.writeRoute uses no receiver fields, so a zero-value darwinRouter
// is a valid handle for its idempotent AF_ROUTE write / ESRCH-swallow logic.
func removeLeftoverRoutes() {
	r := &darwinRouter{}
	parse := func(cidr string) (net.IP, net.IPMask) { _, n, _ := net.ParseCIDR(cidr); return n.IP, n.Mask }
	d1, m1 := parse("0.0.0.0/1")
	d2, m2 := parse("128.0.0.0/1")
	d3, m3 := parse("::/1")
	d4, m4 := parse("8000::/1")
	msgs := []*route.RouteMessage{
		ifaceRouteMsg(unix.RTM_DELETE, d1, m1, 0),
		ifaceRouteMsg(unix.RTM_DELETE, d2, m2, 0),
		v6RejectMsg(unix.RTM_DELETE, d3, m3),
		v6RejectMsg(unix.RTM_DELETE, d4, m4),
	}
	for _, m := range msgs {
		_ = r.writeRoute(m) // best-effort; EEXIST/ESRCH swallowed inside
	}
}
