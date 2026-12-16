# pVPN architecture

This document describes how pVPN is put together: the three processes, the IPC
between them, the two connection modes (tunnel and proxy), the per-OS platform
layer, and the security model. For task-oriented instructions see
[usage.md](usage.md). The authoritative design rationale lives in
[superpowers/specs/2026-12-13-pvpn-macos-and-proxy-mode-design.md](superpowers/specs/2026-12-13-pvpn-macos-and-proxy-mode-design.md);
the original Linux design is in [PROJECT_SPEC.md](PROJECT_SPEC.md).

> **Platform status (milestone M2).** Both Linux and macOS support **tunnel
> mode** (system-wide VPN, the default) and **proxy mode**. The macOS native
> tunnel added in M2 is verified working on real hardware (Apple silicon, live
> Proton account): traffic exits through Proton, DNS is captured in-tunnel, the
> `pf` kill switch holds, and disconnect restores the network. Proxy mode is
> opt-in via `pvpnctl connect --mode proxy` or the TUI mode setting; in it only
> the apps you point at the local SOCKS5/HTTP proxy are protected.
> Unless a section says "macOS", "tunnel mode" below describes the Linux
> implementation; the macOS one is covered in [section 5](#5-platform-layer).

## 1. The three processes

```
pvpn (TUI) ───┐
              ├── Unix socket (newline-delimited JSON) ──▶ pvpnd (root service)
pvpnctl (CLI) ┘                                              ├─ internal/api: login, servers, certificates
                                                             └─ vpn.Connection (one at a time)
                                                                  mode = tunnel | proxy
```

| Binary | Runs as | Role | Source |
|---|---|---|---|
| `pvpnd` | root (systemd on Linux, launchd on macOS) | Owns the Proton session and the single active connection: tunnel/proxy setup, reconnects, certificate rotation, stats | `cmd/pvpnd`, `internal/daemon`, `internal/vpn` |
| `pvpn` | your user | Terminal UI: login, server list/filters, settings, status | `cmd/pvpn`, `internal/tui` |
| `pvpnctl` | your user | Scriptable CLI: `status`, `connect`, `disconnect`, `servers`, `login` | `cmd/pvpnctl` |

**Why the daemon owns the connection.** The connection needs privileges (a
WireGuard interface, routes, nftables and DNS changes in tunnel mode; a
root-owned session store and the proxy listeners in both modes) and must
outlive any UI. Putting it in a root daemon means closing the TUI never
disconnects the VPN, the unprivileged clients need no capabilities, and
scripts (`pvpnctl`, waybar, cron) get the same view as the TUI. `pvpnd` refuses
to start unless it is root.

One connection exists at a time. A new `connect` disconnects the previous one
first (`daemon.doConnect`), and tunnel and proxy mode cannot run
simultaneously.

The TUI also has a standalone fallback (it builds a `vpn.Connection` itself
when no daemon is reachable). That path exists on Linux in tunnel mode only;
proxy mode is daemon-only.

## 2. IPC

Clients talk to the daemon over a Unix domain socket (`config.SocketPath()`):

| OS | Socket |
|---|---|
| Linux | `/run/pvpn/pvpn.sock` |
| macOS | `/var/run/pvpn/pvpn.sock` |

`PVPN_SOCKET` overrides the path for `pvpnd`. The daemon sets the socket to
`root:pvpn` (macOS: `root:admin`), mode `0660`; if that group does not exist it
falls back to `0600` (root only) and logs a warning. The same group also gates the config and
data directories (`0750`) and the shared `config.toml`/`session.enc` (`0660`).

**Wire format** (`internal/ipc/protocol.go`): every message is one JSON object
terminated by `\n`.

```jsonc
// client -> daemon
{"command":"connect","params":{"server":"fastest","protocol":"smart","mode":"proxy"}}
// daemon -> client (response)
{"ok":true}
{"ok":false,"error":"server not found: XX"}
// daemon -> client (push event, unsolicited)
{"type":"state-changed","data":{"state":"Connected","server":"DE#905","country":"DE"}}
```

- **Commands** (`handleCommand`): `status`, `connect`, `disconnect`, `login`,
  `servers`, `settings`, `logout`.
- **`connect` params**: `server` (name, country code or `fastest`), `protocol`
  (`smart` | `wireguard` | `stealth`), `mode` (`tunnel` | `proxy`; empty means
  the `[connection] mode` config default). `connect` returns as soon as the
  attempt is started; the outcome arrives as `state-changed` events (a failure
  is a `state-changed` with `state: "error"`).
- **`status` data** includes `state`, `server`, `server_ip`, `country`,
  `protocol`, `mode`, `proxy_socks5`, `proxy_http`, `duration_sec`,
  `rx_bytes`, `tx_bytes`, and the forwarded port when one exists. `proxy_socks5`
  and `proxy_http` are the *actually bound* listener addresses and are only set
  in proxy mode.
- **Events** pushed to every connected client: `state-changed`, `log`,
  `stats-update`.

`settings` is how the TUI tells the daemon that `config.toml` changed. The TUI
edits the shared file directly (it is group-writable); the daemon calls
`cfg.Reload()` before each connect, so settings such as mode, kill switch and
NetShield are picked up on the next connect. The kill switch is the one setting
applied live to an existing tunnel-mode connection.

## 3. Tunnel mode vs proxy mode

Mode is an attribute of a connection: `tunnel` (default on both Linux and
macOS) or `proxy`. It is
chosen per connect with `pvpnctl connect --mode`, falling back to
`[connection] mode`, which the TUI Settings tab edits. Auto-connect also uses the
configured mode.

| | Tunnel mode (Linux and macOS) | Proxy mode (Linux and macOS) |
|---|---|---|
| WireGuard runs | In the kernel via netlink/`wgctrl` (WireGuard), or userspace on a TUN with a TLS bind (Stealth) | In userspace in `pvpnd`, on a gVisor netstack: no OS network interface |
| What the app sees | Every app on the host is routed through `pvpn0` | Only apps configured to use `127.0.0.1:1080` / `:3128` |
| Host routes | Fwmark policy routing; default traffic into the tunnel table | **Untouched** |
| Host DNS | Switched to Proton's resolver (or custom DNS) via NetworkManager, systemd-resolved, or `/etc/resolv.conf` | **Untouched.** Names are resolved tunnel-side by the netstack |
| Kill switch | nftables, optional, on by default | **None** ("n/a in proxy mode") |
| sysctl hardening | Applied during the connection, reverted afterwards | None |
| Local Agent (feature negotiation) | Yes (mTLS to `10.2.0.1:65432`) | No: features are requested in the certificate |
| "Connected" means | Local Agent session established | WireGuard handshake **and** a DNS probe through the tunnel |
| When the tunnel drops | Kill switch (if on) blocks non-VPN traffic | Proxy requests fail; nothing falls back to direct |
| Port forwarding | NAT-PMP (host network) | NAT-PMP through the netstack + inbound relay to `127.0.0.1:P` |
| Needs `nft`, D-Bus/DNS backend | `nft` if the kill switch is on | No |

Both modes share the Proton API layer (`internal/api`: SRP login, server list,
certificates), protocol selection (`smart` tries WireGuard for 5 s, then falls
back to Stealth for 15 s), certificate reuse, reconnection with backoff, and
state/event reporting, all in `internal/vpn/connection.go`.

### What each mode touches on the host

**Tunnel mode (Linux)** creates the `pvpn0` WireGuard interface, adds policy
rules and a routing table, rewrites DNS through the detected backend, writes the
`pvpn_killswitch` nftables table (and the pre-boot unit state under
`/var/lib/pvpn`), and sets a few IPv4 sysctls. All of it is torn down in
reverse order on disconnect and cleaned up at daemon start/stop.

**Tunnel mode (macOS)** creates a `utunN` interface, installs
split-default and IPv6 reject routes, sets DNS through `scutil`, and loads a `pf`
kill switch into a private anchor; see [section 5](#5-platform-layer). The same
teardown-in-reverse and cleanup-at-start/stop discipline applies.

**Proxy mode** opens two loopback TCP listeners and nothing else. When a proxy
connection starts, `pvpnd` also **removes any active kill switch and the
pre-boot kill-switch state** (`clearLeftoverKillSwitch`), because those rules
would block all of the host's non-proxied traffic and the netstack's own
handshake. Do not rely on a tunnel-mode kill switch surviving a switch to proxy
mode.

## 4. Proxy mode internals

Package map: `internal/proxy` (SOCKS5/HTTP servers and the listener
`Server`), `internal/vpn/netstacktunnel.go` (the netstack WireGuard tunnel),
`internal/vpn/netstackdialer.go` (adapts the netstack to the proxy's `Dialer`),
and `Connection.doConnectProxy` in `internal/vpn/connection.go`.

```
 app ──SOCKS5/HTTP──▶ 127.0.0.1:1080/3128 ──▶ proxy.Server (loopback only)
                                                   │ DialerProvider() per request
                                                   ▼
                                           nsDialer ──▶ gVisor netstack ──▶ wireguard-go ──UDP or TLS──▶ Proton server
                                           (DialContext / DialUDP / LookupHost)
                       (nothing proxied ever touches the host network stack)
```

### Netstack WireGuard tunnel

`netstackTunnel` creates a wireguard-go device on
`tun/netstack` (a gVisor userspace TCP/IP stack) with the tunnel address
`10.2.0.2` and DNS `10.2.0.1`, or the configured custom DNS (IPv4 servers only:
the tunnel is IPv4-only). MTU is 1420 for WireGuard and 1320 for Stealth. Keys,
peer and endpoint come from the same certificate flow as tunnel mode; Stealth
replaces only the outer transport (the WireGuard `conn.Bind`), so it works
unchanged. There is no TUN device and no OS interface, so there is nothing to
route or clean up on the host.

### The `Dialer` seam

`internal/proxy/dialer.go` defines the only way proxy code reaches the network:

```go
type Dialer interface {
    DialContext(ctx context.Context, network, address string) (net.Conn, error)
    DialUDP() (net.PacketConn, error)
    LookupHost(ctx context.Context, host string) ([]string, error)
}
type DialerProvider func() Dialer // nil while the tunnel is down
```

The proxy package never imports the VPN code and never calls `net.Dial`; the VPN
package supplies `nsDialer`, backed by the netstack. This is what guarantees
proxied traffic cannot leak onto the host network, and it lets the proxy be
tested against a fake dialer. Handlers call the `DialerProvider` **per
request**, so a reconnect is picked up automatically and a down tunnel is
visible immediately.

### SOCKS5 server (`socks5.go`)

- RFC 1928, **no-authentication only** (method `0x00`); other methods are
  refused with `0xFF`.
- Commands: `CONNECT` and `UDP ASSOCIATE` (a loopback UDP relay bound to
  `127.0.0.1`, pinned to the first client address, living as long as the TCP
  control connection). `BIND` gets reply `0x07` (command not supported).
- Address types: IPv4 and domain name. **IPv6 destinations get `0x08`** (address
  type not supported), because the tunnel is IPv4-only. Fragmented UDP
  datagrams are dropped.
- Domain names are passed to the tunnel (`DialContext` / `LookupHost`), so they
  are resolved tunnel-side.
- A 10 s handshake deadline stops idle clients pinning a goroutine.

### HTTP proxy (`http.go`)

- `CONNECT host:port` tunnelling (default port 443), with any bytes the client
  pipelined behind the request forwarded to the origin.
- Plain-HTTP absolute-URI forwarding (`GET http://host/path`, default port 80),
  keep-alive aware, with hop-by-hop headers stripped and `Expect: 100-continue`
  terminated at the proxy.
- No proxy authentication. 90 s idle timeout per request head.

### Listeners (`server.go`)

`proxy.New` validates and binds both listeners, then serves them:

- **Loopback only.** Any address whose host is not loopback (or a hostname that
  does not resolve exclusively to loopback) is rejected with an error naming the
  config key: `proxy.socks5_listen must be a loopback address: "0.0.0.0:1080"`.
- **Address in use** is reported by key: `127.0.0.1:1080 is already in use
  (proxy.socks5_listen)`.
- `socks5_listen` is required; an empty `http_listen` disables the HTTP proxy.
- The server is created once per proxy session and stays bound across tunnel
  reconnects; it is closed on disconnect or a failed overall connect. The
  listener is bound **before** any tunnel is built, so a bad or busy address
  fails the connect immediately.

### "Connected" check and smart fallback

Without the Local Agent, a proxy connection counts as connected only when both
hold (`waitProxyReady`):

1. WireGuard reports a non-zero last-handshake time, and
2. a DNS lookup of a fixed name (`proton.me`) through the netstack to the tunnel
   resolver succeeds.

The DNS probe also drives the first handshake, polled every 250 ms with a 2 s
per-probe cap. In `smart` mode WireGuard gets 5 s; on failure the daemon requests
fresh keys and a new certificate and retries with Stealth (15 s), exactly like
tunnel mode. An explicit `--protocol` uses a 15 s window.

### Fail-closed behaviour

If the tunnel is down or reconnecting, the `DialerProvider` returns nil and:

| Client | Result |
|---|---|
| SOCKS5 | Reply `0x01` (general failure) |
| HTTP proxy | `502 Bad Gateway` |

There is no fallback to a direct connection. Reconnection reuses the normal
`monitorConnection`/`doReconnect` machinery (exponential backoff, certificate
rate-limit handling) with the same connected-check; the listeners remain bound
meanwhile. Features requested through the certificate (NetShield, VPN
Accelerator, Moderate NAT, port-forwarding flag) are honoured; the Local Agent,
and therefore live feature negotiation, is not used in proxy mode.

### Port forwarding (proxy mode)

Port forwarding works in proxy mode as well as tunnel mode (spec §11). Because
proxy mode has no OS network interface, both halves run inside the netstack, and
each is isolated behind a seam exactly as the proxy servers are behind the
`Dialer`.

**Getting the port (NAT-PMP through the netstack).** The NAT-PMP exchange sits
behind a `natPMPTransport` seam (`internal/vpn/portforward.go`). In tunnel mode
the transport is the host `go-nat-pmp` client on the real network (unchanged).
In proxy mode it is `netstackNATPMP` (`internal/vpn/natpmp_netstack.go`), a
plain RFC-6886 client that speaks to the gateway on a fresh tunnel-side UDP
socket supplied by `nsNATPMPDialer` (`internal/vpn/nslistener.go`). The
`PortForwarder` drives the mapping and its renewal identically in both modes;
only the transport differs, so tunnel-mode behaviour is untouched.

**Delivering inbound traffic (the relay).** `proxy.Relay`
(`internal/proxy/relay.go`) listens *inside* the tunnel on the forwarded port E
and forwards to the user's local app on `127.0.0.1:E`. It reaches the network
only through two seams: a `NetListener` for binding inside the tunnel (the
netstack, via `nsListener`) and a `HostDialer` for dialing the local app on the
real OS loopback (`net.Dial`). TCP is relayed per connection; UDP is relayed
per peer through a NAT table with 60 s idle eviction. Like the proxy code, the
relay never imports the VPN package.

**Wiring.** Both are built in `doConnectProxy` when the certificate grants port
forwarding, bound to the current netstack. `PortForwarder.onPort` fires whenever
the mapped port *value* changes and calls `Relay.Retarget(port)`, which rebinds
the inside-tunnel listeners to the new port; it is also primed once at startup
in case a grant landed before the callback was registered. Like the proxy
listeners, the forwarder and relay are rebuilt per tunnel (reconnect and smart
fallback each create a fresh netstack) and torn down with the connection.
Status surfaces the mapped port and whether a local app is bound to it — see the
`pvpnctl status` `Port fwd:` line in [usage.md](usage.md#checking-status).

## 5. Platform layer

OS-specific behaviour sits behind small interfaces and build-tagged files
(`*_linux.go`, `*_darwin.go`) in `internal/vpn`, `internal/config`,
`internal/daemon` and `internal/api`. `vpn.Connection` keeps the orchestration
and talks to `Tunnel`, `Router`, `KillSwitch`, `network.DNSBackend`, and the
daemon's network/sleep monitors only through those seams. `internal/platform`
defines `ErrUnsupported`, returned by platform stubs for behaviour that is not
implemented. As of M2 the macOS platform layer has real implementations of
`Tunnel`, `Router`, `KillSwitch`, the `scutil` DNS backend and the network/wake
monitors (utun, `PF_ROUTE`, a `pf` anchor, `scutil`), replacing the M0/M1 stubs.
They are used when the connection mode is `tunnel`; the proxy-mode path does not
touch them and is unchanged.

| Concern | Linux | macOS (M2) |
|---|---|---|
| Config dir | `/etc/pvpn` | `/Library/Application Support/pvpn` |
| Data dir (`session.enc`, `servers.json`, kill switch state) | `/var/lib/pvpn` | `/Library/Application Support/pvpn` |
| IPC socket | `/run/pvpn/pvpn.sock` | `/var/run/pvpn/pvpn.sock` |
| Service | systemd `pvpnd.service` | launchd `com.pvpn.pvpnd` (`/Library/LaunchDaemons/com.pvpn.pvpnd.plist`) |
| Logs | journald | `/Library/Logs/pvpn/pvpnd.log` |
| Session-key source | `/etc/machine-id` | `kern.uuid` sysctl (`unix.Sysctl`, no cgo) |
| Default-route detection (gates connect and reconnect) | netlink | `PF_ROUTE` routing-table dump (`golang.org/x/net/route`): an up IPv4 default route with a gateway |
| Tunnel (tunnel mode) | kernel WireGuard / Stealth on TUN | `utunN` device (`10.2.0.2` to `10.2.0.1`) running WireGuard, Stealth (TLS) or `smart` |
| Router | fwmark policy routing | Split-default IPv4 routes (`0.0.0.0/1`, `128.0.0.0/1`) via the utun, plus IPv6 reject routes (`::/1`, `8000::/1`) with a loopback gateway; a `/32` host route pins the server to the physical gateway (never the tunnel); refuses to connect if another VPN owns the default route |
| Kill switch | nftables + systemd pre-boot unit | `pf` anchor `com.apple/250.pvpn` (allow-list incl. the tunnel interface, then `block drop out quick all`, no established exemption), persisted by a marker and re-applied by `pvpnd` at start; **no pre-boot protection** |
| DNS backend | NetworkManager / systemd-resolved / `/etc/resolv.conf` | `scutil` (tunnel resolver `10.2.0.1` becomes the default resolver) in tunnel mode; not used in proxy mode |
| sysctl hardening | `arp_ignore`, `arp_announce`, `rp_filter` | no-op |
| `ForceCleanup` at daemon start/stop | removes leftover interface, rules, DNS, nft table | removes leftover routes and `scutil` keys; flushes the `pf` anchor only when the kill-switch marker is absent (fail closed); nothing to clean in proxy mode |
| Network-change and wake events | netlink + logind | `PF_ROUTE` socket monitor (network change) and a clock-jump monitor (wake); reconnects also rely on the connection's own monitor |
| Proxy mode | yes | yes |

### macOS specifics

- `pvpnd` runs as a root LaunchDaemon (`RunAtLoad`, `KeepAlive` restarting it
  after a non-successful exit), with stdout/stderr going to
  `/Library/Logs/pvpn/pvpnd.log` and `HOME=/var/root`.
- The session store is encrypted with a key derived from `kern.uuid`, which is
  stable across reboots and readable without root, the macOS counterpart of
  `/etc/machine-id`.
- Default-route detection is a read of the kernel routing table; no traffic is
  sent. The daemon waits (up to 90 s) for a default route before requesting a
  certificate, which handles the window right after wake.
- The macOS tunnel is verified working on real hardware. The config default on
  macOS is `mode = "tunnel"` (same as Linux), so a fresh install uses the full
  tunnel without any flag; pass `--mode proxy` for the per-app proxy instead.
  The socket and data directories use the built-in `admin` group instead of
  `pvpn`.
- Tunnel mode refuses to connect if another VPN already owns the default route
  (conflict guard).
- The kill switch has **no pre-boot protection on macOS**. Linux loads its
  rules from a systemd unit before the network is up; macOS has no early-boot
  hook, so between boot and `pvpnd` starting under launchd nothing is enforced.
  Once running, `pvpnd` re-applies the persisted kill switch at startup, using
  the pinned Proton API IPs. This boot-window gap is a known limitation.
- Network-change (`PF_ROUTE`) and wake (clock-jump) monitors nudge the
  connection when the network changes or the Mac wakes. As a backstop, the
  connection's own health monitor checks the WireGuard handshake every 10 s and
  reconnects once it has been stale (older than 3 minutes) for three
  consecutive checks. Proxied requests fail in the meantime in proxy mode.

## 6. Security model

### Tunnel mode (Linux)

- **Kill switch (nftables).** The `pvpn_killswitch` table drops all non-VPN
  traffic while the kill switch is enabled (the default). It is installed before
  the handshake so the connect itself is shielded, and allows only loopback, the
  tunnel interface, the Proton server, pre-resolved Proton API IPs (so a
  reconnect needs no DNS egress), RFC 1918 LAN ranges and DHCP. A second chain
  covers forwarded traffic from containers and VMs. It is
  re-verified after connect (`VerifyKillSwitch`): if the kernel state disagrees
  with the daemon's intent, the connection is torn down and the connect fails
  rather than leaving you unprotected. A persisted state file plus
  `pvpn-preboot-killswitch.service` reinstates the rules at boot before the
  network comes up.
- **Routing.** Fwmark-based policy routing sends all unmarked (application)
  traffic to a table whose default route is the tunnel, so it never consults the
  main table. This is the mitigation for TunnelVision-class attacks.
- **DNS.** DNS is switched to Proton's resolver (or your custom DNS) through the
  detected backend and restored on disconnect. Custom DNS bypasses NetShield.
- **IPv6.** Proton tunnels are IPv4-only, so unmarked IPv6 is routed into the
  VPN table and blackholed instead of leaking over the main table's IPv6 route.
- **ARP/LAN hardening.** `arp_ignore=2`, `arp_announce=2`, `rp_filter=1` are set
  for the duration of the connection and reverted from saved values on teardown.
- **IPC.** The socket and shared files are `root:pvpn` `0660`; only members of
  the `pvpn` group (macOS: `admin`) can drive the daemon.

### Tunnel mode (macOS)

Same intent as the Linux model, with macOS mechanisms; verified working on real
hardware:

- **Kill switch (`pf`).** Rules live in anchor `com.apple/250.pvpn` (Apple's stock
  `pf.conf` already evaluates `com.apple/*`, so no system file is edited): an
  allow-list for loopback, the tunnel interface (`pass out on utunN`, added once
  the utun exists), the Proton server, pinned API IPs, RFC 1918 LAN and
  DHCP, then `block drop out quick all`. There is deliberately no
  established/keep-state exemption, and existing states are killed when it is
  enabled. A persisted marker lets `pvpnd` re-apply it at startup, and a clean
  `pvpnd` shutdown always flushes the anchor so Ctrl-C restores the network.
- **Known gap.** There is no macOS equivalent of the Linux pre-boot unit, so the
  kill switch is **not** enforced between boot and `pvpnd` starting.
- **Routing and IPv6.** A `/32` host route pins the Proton server to the physical
  gateway (never the tunnel — the gateway-follow deliberately ignores `utunN`
  interfaces so it cannot loop the transport back into the tunnel). Split-default
  routes cover all IPv4; `::/1` and `8000::/1` reject routes (each with a
  loopback gateway, which macOS requires) stop IPv6 from leaking around the
  IPv4-only tunnel.
- **DNS.** `scutil` keys make the tunnel resolver the default resolver and are
  removed on disconnect and by `ForceCleanup`.
- **Other VPNs.** Connect is refused if another VPN already owns the default route.

### Proxy mode (both OSes)

Proxy mode is a different trade-off. It deliberately changes nothing on the
host, which makes it safe to run alongside anything but also means it offers
**per-app, not per-device, protection**:

- **No host kill switch.** If an app is not configured to use the proxy, or the
  proxy is not running, that app talks directly to the internet. Proxy mode does
  not and cannot block it. (Status shows `Kill switch: n/a (proxy mode)`.)
- **Fail-closed per request.** For apps that *are* pointed at the proxy, a down
  tunnel yields a SOCKS5 general failure or an HTTP 502, never a direct
  connection.
- **DNS leaks are the client's responsibility.** The proxy resolves names
  tunnel-side only if the client sends the hostname. `socks5h://` does; plain
  `socks5://` makes the client resolve locally and leaks the lookup to the host
  resolver. Use `socks5h://` (and an HTTP proxy for HTTP clients that send the
  hostname in `CONNECT`).
- **Loopback only, no auth.** Listeners are restricted to loopback, but they
  have no authentication, so any local process (any local user) that can reach
  the port can use your VPN.
- **IPv6.** The tunnel is IPv4-only; SOCKS5 IPv6 destinations are refused.
- **Daemon privilege.** `pvpnd` still runs as root in proxy mode, because it
  owns the root-only session store and the IPC socket.
