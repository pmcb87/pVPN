#!/usr/bin/env bash
#
# pvpn-recover-macos.sh — restore macOS networking after pVPN left it broken.
#
# Run this when the network is unreachable because pvpnd crashed, was killed, or
# got stuck with the full-tunnel kill switch still active (symptom: "network is
# unreachable" / no connectivity even though you are not connected). It is the
# alternative to rebooting.
#
# It is SAFE to run at any time and is idempotent — every step is best-effort and
# skips cleanly if there is nothing to undo. NOTE: if pVPN is currently connected,
# this WILL disconnect it (that is the point).
#
# It mirrors the daemon's own teardown (vpn.ForceCleanup + vpn.ShutdownKillSwitch)
# but applies it UNCONDITIONALLY, because here you are explicitly asking for the
# network back:
#   1. stop pvpnd                 (dropping the utun also removes its routes)
#   2. flush the pf kill-switch anchor   -> re-opens egress
#   3. remove the kill-switch marker     -> a later pvpnd start won't re-block
#   4. delete leftover pVPN routes       -> the IPv6 reject routes survive a crash
#   5. remove the pVPN scutil DNS keys   -> they survive a crash too (configd holds them)
#   6. flush the DNS cache
#
# Needs root; it re-runs itself with sudo if you don't start it as root.

set -u

ANCHOR="com.apple/250.pvpn"
DATADIR="/Library/Application Support/pvpn"
MARKER="$DATADIR/killswitch.state"
SOCKET="/var/run/pvpn/pvpn.sock"

if [[ "$(uname)" != "Darwin" ]]; then
  echo "pvpn-recover: this script is for macOS only." >&2
  exit 1
fi

# Re-exec with sudo if not root (every step below needs root).
if [[ "$(id -u)" -ne 0 ]]; then
  echo "pvpn-recover: root required; re-running with sudo…"
  SELF="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
  exec sudo "$SELF" "$@"
fi

# --- Diagnostics: capture the blocked state BEFORE clearing anything, so we can
# see which teardown steps the daemon skipped (pf anchor still loaded? marker
# still present? reject routes? scutil DNS keys?). Appended to a debug log and
# echoed to the terminal. ---
DEBUG_LOG="${TMPDIR:-/tmp}/pvpn-recover-debug.log"
{
  echo "===================================================================="
  echo "pvpn-recover DEBUG  $(date '+%Y-%m-%d %H:%M:%S')"
  echo "-- pvpnd process --"
  pgrep -lx pvpnd || echo "   pvpnd NOT running"
  echo "-- kill-switch marker ($MARKER) --"
  ls -la "$MARKER" 2>&1 || echo "   marker ABSENT (ClearPrebootKillSwitch ran)"
  echo "-- pf status --"
  pfctl -s info 2>&1 | grep -i '^Status:' || echo "   (pfctl -s info failed)"
  echo "-- pf kill-switch anchor rules ($ANCHOR) --"
  anchor_rules="$(pfctl -a "$ANCHOR" -sr 2>&1)"
  if [[ -n "$anchor_rules" ]]; then echo "$anchor_rules"; else echo "   (anchor EMPTY — kill switch already flushed)"; fi
  echo "-- pVPN IPv4 split-default routes --"
  netstat -rn -f inet 2>/dev/null | grep -E '(^|[[:space:]])(0\.0\.0\.0/1|128\.0\.0\.0/1)' || echo "   (none — removeLeftoverRoutes ran or utun gone)"
  echo "-- pVPN IPv6 reject routes --"
  netstat -rn -f inet6 2>/dev/null | grep -E '::/1|8000::/1' || echo "   (none)"
  echo "-- pVPN scutil DNS keys --"
  printf 'show State:/Network/Service/pvpn/DNS\n' | scutil 2>&1 | head -4
  echo "-- default route / reachability --"
  route -n get default 2>&1 | grep -E 'gateway:|interface:' || echo "   (no default route)"
  ping -c1 -t2 1.1.1.1 >/dev/null 2>&1 && echo "   ping 1.1.1.1 OK (network NOT blocked)" || echo "   ping 1.1.1.1 FAILS (network blocked)"
  echo "===================================================================="
# Keep the debug log owner-only (root): it holds DNS keys, routes, pf anchor
# rules and reachability — the same class of data the daemon log is kept at
# 0600 for — and it may land in a shared /tmp when sudo clears TMPDIR.
} 2>&1 | tee -a "$DEBUG_LOG"
chmod 0600 "$DEBUG_LOG" 2>/dev/null || true
echo

echo "pvpn-recover (macOS): restoring networking…"

# 1. Stop the daemon (graceful, then force). Killing pvpnd drops the utun, which
#    makes the kernel remove the utun-scoped split-default routes on its own.
if pgrep -x pvpnd >/dev/null 2>&1; then
  echo "  • stopping pvpnd…"
  pkill -TERM -x pvpnd 2>/dev/null || true
  for _ in 1 2 3 4 5; do
    pgrep -x pvpnd >/dev/null 2>&1 || break
    sleep 1
  done
  pkill -KILL -x pvpnd 2>/dev/null || true
else
  echo "  • pvpnd not running"
fi

# 2. Flush the pf kill-switch anchor. This is what actually unblocks egress: an
#    empty anchor passes all traffic. pf itself is left as-is.
echo "  • flushing pf kill-switch anchor ($ANCHOR)…"
pfctl -a "$ANCHOR" -F all >/dev/null 2>&1 || true

# 3. Remove the kill-switch marker so the next pvpnd start does not re-apply it.
echo "  • removing kill-switch marker…"
rm -f "$MARKER" 2>/dev/null || true

# 4. Delete leftover pVPN policy routes. The two IPv6 reject routes are not tied
#    to the utun, so they outlive a crashed daemon and must be removed or all
#    IPv6 stays rejected. The IPv4 split-defaults are usually gone with the utun
#    already; deleting them is harmless if so.
echo "  • deleting leftover pVPN routes…"
route -n delete -inet  0.0.0.0/1   >/dev/null 2>&1 || true
route -n delete -inet  128.0.0.0/1 >/dev/null 2>&1 || true
route -n delete -inet6 ::/1        >/dev/null 2>&1 || true
route -n delete -inet6 8000::/1    >/dev/null 2>&1 || true

# 5. Remove the pVPN scutil DNS keys. configd keeps them after a crash, so DNS
#    stays pointed at the dead tunnel until they are removed.
echo "  • restoring DNS (removing pVPN scutil keys)…"
scutil >/dev/null 2>&1 <<'EOF' || true
open
remove State:/Network/Service/pvpn/IPv4
remove State:/Network/Service/pvpn/DNS
quit
EOF

# 6. Flush the DNS cache.
echo "  • flushing DNS cache…"
dscacheutil -flushcache 2>/dev/null || true
killall -HUP mDNSResponder 2>/dev/null || true

# 7. Remove a stale control socket so a fresh pvpnd can bind.
rm -f "$SOCKET" 2>/dev/null || true

echo "pvpn-recover: done — networking should be restored."

# 8. Non-fatal connectivity probe.
echo -n "  • IPv4 check… "
if ping -c 1 -t 3 1.1.1.1 >/dev/null 2>&1; then
  echo "OK"
else
  echo "no ping (could be filtered ICMP — try a browser)"
fi
echo -n "  • DNS check…  "
if dscacheutil -q host -a name www.apple.com 2>/dev/null | grep -q ip_address; then
  echo "OK"
else
  echo "no resolve yet (give it a few seconds)"
fi
