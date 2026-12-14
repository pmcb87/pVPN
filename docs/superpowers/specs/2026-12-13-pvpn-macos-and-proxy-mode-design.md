# pVPN: macOS support, proxy mode and profiles — design

**Date:** 2026-12-13
**Status:** Approved in brainstorming; awaiting written-spec review
**Base:** fork of [YourDoritos/pVPN](https://github.com/YourDoritos/pVPN) at `dbcc927` (2026-12-11)

## 1. Summary

pVPN is an unofficial, Linux-only Proton VPN client written in Go: a root daemon
(`pvpnd`), a terminal UI (`pvpn`) and a CLI (`pvpnctl`). This project forks it and
adds three things:

1. **macOS support**: the same daemon, TUI and CLI on macOS, with full-tunnel VPN,
   DNS, IPv6 leak blocking, a pf kill switch and launchd integration.
2. **Proxy mode** (macOS and Linux): the WireGuard tunnel runs inside the daemon on
   a userspace network stack and is exposed as local SOCKS5 and HTTP proxies, so
   only the apps pointed at the proxy use the VPN. Host routing, DNS and firewall
   are left alone.
3. **Profiles and richer live stats** (both OSes), and **port forwarding in proxy
   mode**.

The work is offered upstream; if the maintainer declines, it continues as a fork.

## 2. Background

### 2.1 Why fork pVPN

No existing tool is both Proton-aware and macOS-capable:

- Proton's official CLI (`ProtonVPN/proton-vpn-cli`) is Linux-only and not a TUI.
- Vortix runs on macOS but only manages WireGuard/OpenVPN files the user supplies:
  no Proton login, server list or load.
- Proton's macOS app has no scripting interface, and its split tunneling
  (experimental since 6.1.0) only *excludes* apps; it cannot route only selected
  apps through the VPN.

pVPN already implements, for Linux: Proton login (SRP and 2FA), the server list with
load and Tor/Streaming/P2P/Secure Core filters, WireGuard and Stealth protocols,
certificate rotation, kill switch (nftables, including pre-boot rules),
NetShield, VPN Accelerator, Moderate NAT, NAT-PMP port forwarding with renewal,
auto-connect and reconnection. That is about 17,000 lines of Go with 25 test files.

### 2.2 What in pVPN is Linux-specific

Compiled with `GOOS=darwin`, only `internal/stealth/tlsbind.go` fails, because of
`syscall.SO_MARK`. The Linux-only behaviour is otherwise in runtime calls:

| Area | Files | Linux mechanism |
|---|---|---|
| Kernel WireGuard | `internal/vpn/wireguard.go` | netlink + wgctrl |
| Userspace WireGuard (Stealth) | `internal/stealth/stealth.go`, `tlsbind.go` | wireguard-go on Linux TUN, `SO_MARK` |
| Routing | `internal/vpn/routes.go`, `cleanup.go` | netlink policy routing with fwmark |
| Kill switch | `internal/vpn/killswitch.go`, `preboot.go` | nftables, systemd pre-boot unit |
| DNS | `internal/network/*` | `DNSBackend` interface: NetworkManager, systemd-resolved, resolv.conf |
| Network and sleep events | `internal/daemon/netmon.go`, `sleep.go` | netlink, logind over D-Bus |
| Default-route checks | `internal/vpn/connection.go` (`hasDefaultRoute`, `WaitForDefaultRoute`) | netlink |
| Service install | `install.sh`, `dist/*.service` | systemd, `groupadd` |
| Paths | `internal/config/paths.go`, `internal/ipc/protocol.go` | `/etc/pvpn`, `/var/lib/pvpn`, `/run/pvpn/pvpn.sock` |

`internal/api` (Proton API client) and the TUI have no Linux dependencies.
`DNSBackend` is the only existing platform interface.

### 2.3 Libraries and licensing

- `github.com/ProtonMail/go-srp` (MIT) handles login.
- `github.com/ProtonVPN/go-vpn-lib` (GPL-3.0) provides Ed25519 keys and the "local
  agent", a TLS session to `10.2.0.1:65432` used to set features on a live
  connection. Its dialer is hardcoded (`net.Dialer` in `localAgent/socket.go`), so
  it can only connect through the host network stack.
- `golang.zx2c4.com/wireguard` (the pinned version) includes `tun/netstack`
  (gVisor), which proxy mode uses.
- `github.com/jackpal/go-nat-pmp` dials with `net.DialUDP` and does not export its
  transport hook.
- pVPN is GPL-3.0, so this project is GPL-3.0.

### 2.4 Proton API identity

Proton publishes no API for third-party clients. pVPN sends
`x-pm-appversion: linux-vpn@<version>` (`internal/api/appversion.go`) and updates the
version from Proton's `python-proton-vpn-api-core` repo. The macOS build keeps
**exactly the same** identity headers as the Linux build, so this fork adds no new
risk. Proton may still block or change the API; that risk exists upstream too.

## 3. Goals and non-goals

**Goals**

- On macOS: login, browse and filter servers, and connect in full-tunnel or proxy
  mode, with kill switch, NetShield, port forwarding, auto-connect at boot,
  reconnection, live stats and profiles.
- On Linux: everything pVPN does today, plus proxy mode, profiles and the new stats.
- Paid plans are the main target; free accounts must work (free servers only).
- Upstream-friendly code: small, reviewable changes and no gratuitous renames.

**Non-goals for this design**

- Per-app isolation on Linux using network namespaces (later).
- ProxyBridge integration on macOS (later; it works manually against the SOCKS5
  proxy without any code).
- A signed macOS Network Extension, or any per-app routing on macOS beyond proxy mode.
- Running a full tunnel and a proxy at the same time.
- Windows.
- Changing pVPN's Proton API identity.

## 4. Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | Fork pVPN rather than start a new project | Reuses working code for the most fragile part, Proton's undocumented API |
| D2 | One connection at a time, `mode = tunnel \| proxy` | Two connections would cost two Proton sessions and create a tunnel inside a tunnel |
| D3 | Proxy mode ships before the macOS full tunnel | Smaller, useful sooner, and cannot break host networking |
| D4 | Proxy mode sets features through the certificate, not the local agent | The local agent can only dial through the host stack (§2.3). Proton's downloadable WireGuard configs work this way. Checked by gate G1 (§13) |
| D5 | Proxy listeners bind to loopback only | No exposure to the LAN |
| D6 | macOS DNS goes through `scutil` (dynamic store), not `networksetup` | Changes live in memory and vanish on reboot or crash; no persisted network preferences to restore |
| D7 | macOS kill switch uses a pf anchor under `com.apple/`, with a `pfctl -E` reference token | Apple's default `pf.conf` already loads `com.apple/*`, so no system file is edited. The token avoids disabling pf for other users |
| D8 | Profiles live in the daemon-owned config and are edited over IPC | `/etc/pvpn/config.toml` is root-owned; this keeps one writer |
| D9 | Same identity headers on every OS | §2.4 |

## 5. Milestones

Each milestone ends with CI green on Linux and macOS and a usable result. Each gets
its own implementation plan.

| # | Scope | Result |
|---|---|---|
| M0 | Platform layer (§6.2). Move Linux code behind interfaces with build-tagged files, with no Linux behaviour change. Darwin stubs return `ErrUnsupported`. Fix the `SO_MARK` build break. Add a macOS CI job (build, vet, unit tests). | Builds on macOS; Linux unchanged; all existing tests pass |
| M1 | Proxy mode on both OSes (§7). macOS basics needed to run the daemon: paths, the `pvpn` group, IPC socket and launchd install (§6.4, §8.6). The IPC socket's peer authorization uses group permissions, as on Linux. | Usable on macOS through SOCKS5 and HTTP |
| M2 | macOS full tunnel (§8): utun, routes, DNS, IPv6 blocking, pf kill switch, network-change and wake handling, Stealth, conflict detection, crash cleanup. NAT-PMP port forwarding in tunnel mode (existing code, unchanged). | Replaces the Proton app on macOS |
| M3 | Profiles (§9) and live stats (§10) on both OSes | One-key connect; richer status tab |
| M4 | Port forwarding in proxy mode (§11) | P2P through the proxy |

## 6. Architecture

### 6.1 Processes

```
pvpn (TUI) ──┐
             ├── Unix socket ──▶ pvpnd (root service)
pvpnctl ─────┘                    ├─ internal/api: login, servers, certificates (shared)
                                  └─ vpn.Connection: one at a time, mode = tunnel | proxy
                                       ├─ tunnel: Tunnel + Router + DNSBackend + KillSwitch (per-OS)
                                       └─ proxy:  netstack Tunnel + SOCKS5/HTTP listeners on loopback
```

The daemon owns the connection, so closing the TUI does not disconnect. This is
unchanged from pVPN.

### 6.2 Platform layer (M0)

`vpn.Connection` keeps its orchestration (connect, reconnect with backoff,
certificate reuse and rotation, local agent, port forwarding, state and events).
It reaches OS-specific behaviour only through these interfaces, which are built
per OS from `*_linux.go` and `*_darwin.go` files:

```go
// Tunnel is a WireGuard device: kernel, userspace on an OS TUN, or userspace on netstack.
type Tunnel interface {
    Up(cfg *TunnelConfig) error   // keys, peer, endpoint, address, MTU, optional Stealth bind
    Down() error
    Stats() (*PeerStats, error)   // rx/tx bytes, last handshake
    InterfaceName() string        // "" for netstack
}

// Router steers host traffic into a Tunnel without routing loops (tunnel mode only).
type Router interface {
    Up(tunnelIf string, serverIP net.IP) error
    Down() error
    RefreshLAN()                  // existing LAN-snapshot behaviour on Linux; gateway follow on macOS
}

// KillSwitch blocks non-tunnel traffic (tunnel mode only).
type KillSwitch interface {
    Enable(serverIP net.IP, apiIPs []net.IP) error
    Disable() error
    IsEnabled() bool
    RefreshAPIIPs(ips []net.IP) error
}

// NetEvents reports network changes and wake from sleep to the daemon.
type NetEvents interface {
    Start(onNetworkChange, onWake func()) error
    Stop()
}

// network.DNSBackend: existing interface, unchanged. New darwin implementation.
```

Platform helpers also become per-OS functions: `hasDefaultRoute`,
`WaitForDefaultRoute`, `CleanupIfNoTunnel`, `ForceCleanup`, and the pre-boot kill
switch writers. `TLSBind.SetMark` is a no-op on darwin; on macOS the host route to
the server prevents loops (§8.2).

Implementations:

| Interface | Linux | macOS |
|---|---|---|
| Tunnel (WireGuard) | kernel via netlink and wgctrl (existing) | wireguard-go on utun |
| Tunnel (Stealth) | wireguard-go on TUN with TLSBind (existing) | wireguard-go on utun with TLSBind |
| Tunnel (proxy) | wireguard-go on netstack (shared) | same |
| Router | policy routing with fwmark (existing) | §8.2 |
| KillSwitch | nftables (existing) | pf anchor (§8.4) |
| DNSBackend | NM / resolved / resolv.conf (existing) | `scutil` (§8.3) |
| NetEvents | netlink + logind (existing) | `PF_ROUTE` socket + clock-jump wake detection (§8.5) |

M0 refactors only. Linux keeps exactly its current behaviour, which the existing
tests and CI check.

### 6.3 Connection modes

`connect` takes a `mode` (`tunnel` default, or `proxy`). Mode is a connection
attribute set by profiles or the connect command, and the last-used mode is
remembered in config (`[connection] mode`).

- **tunnel**: as today. Tunnel, then Router, DNS, optional KillSwitch, local agent,
  optional port forwarding.
- **proxy**: netstack Tunnel and proxy listeners (§7). No Router, DNS or KillSwitch.
  When a proxy connection starts, any active kill switch rules are removed,
  including Linux pre-boot rules; otherwise they would block the proxy's own
  WireGuard traffic. The status shows "kill switch: n/a in proxy mode".

### 6.4 Paths and service per OS

| Item | Linux (unchanged) | macOS |
|---|---|---|
| Config | `/etc/pvpn/config.toml` | `/Library/Application Support/pvpn/config.toml` |
| Session | `/var/lib/pvpn/session.enc` | `/Library/Application Support/pvpn/session.enc` |
| IPC socket | `/run/pvpn/pvpn.sock` (root:pvpn 0660) | `/var/run/pvpn/pvpn.sock` (root:pvpn 0660) |
| Group | `groupadd -r pvpn`, user added | `dseditgroup -o create pvpn`, user added |
| Service | `pvpnd.service` (systemd) | `/Library/LaunchDaemons/com.github.yourdoritos.pvpnd.plist` (RunAtLoad, KeepAlive) |
| Binaries | `/usr/local/bin` | `/usr/local/bin` |

`install.sh` and `uninstall.sh` gain a macOS branch. Release CI adds
`darwin/arm64` and `darwin/amd64` binaries.

## 7. Proxy mode (M1)

### 7.1 Tunnel

The daemon creates a wireguard-go device on
`tun/netstack.CreateNetTUN([10.2.0.2], [10.2.0.1 or custom DNS], 1420)`. The keys,
peer, endpoint and Stealth option are the same as tunnel mode; Stealth only
replaces the outer transport (`conn.Bind`), so it works unchanged. `Stats()` reads
the device's UAPI output, as `StealthManager.Stats` does today.

### 7.2 Listeners

Configuration (new `[proxy]` section):

```toml
[proxy]
socks5_listen = "127.0.0.1:1080"
http_listen   = "127.0.0.1:8080"   # empty string disables the HTTP proxy
```

Addresses must be loopback. Anything else is rejected at config load, with an
error naming the key.

- **SOCKS5** (RFC 1928): no-auth method only; `CONNECT` and `UDP ASSOCIATE`; IPv4
  and domain-name address types. IPv6 targets get reply `0x08` (address type not
  supported) because the tunnel is IPv4-only. `BIND` gets `0x07` (command not
  supported).
- **HTTP proxy**: `CONNECT` tunnelling, plus absolute-URI forwarding for plain
  HTTP.
- Outbound connections dial through the netstack (`Net.DialContext`), so nothing
  proxied ever uses the host network.

### 7.3 DNS

Domain names received by either proxy are resolved through the tunnel at
`10.2.0.1`, or at the configured custom DNS servers, which are also reached through
the tunnel. NetShield therefore applies. Clients that resolve names themselves
(`socks5://` rather than `socks5h://`) leak their lookups to the host resolver.
The README and the proxy section of the status tab say to use `socks5h://`.

### 7.4 Features

NetShield level, VPN Accelerator (`SplitTCP`), Moderate NAT (`RandomNAT` inverted
as pVPN does today) and port forwarding are requested in the certificate
(`api.CertificateFeatures`). The local agent is not started in proxy mode.
Changing a feature in proxy mode triggers a reconnect with a newly requested
certificate. If gate G1 fails, the fallback is a minimal `replace` of go-vpn-lib
that accepts a dialer, offered to Proton upstream.

### 7.5 Failure behaviour

If the tunnel is down or reconnecting, proxy requests fail: the SOCKS5 reply is
`0x01` (general failure) and HTTP returns `502`. Nothing falls back to direct.
Reconnection uses the existing `monitorConnection` and `doReconnect` logic.
Listeners stay bound while reconnecting and close on disconnect.

## 8. macOS full tunnel (M2)

### 8.1 Tunnel

wireguard-go on `tun.CreateTUN("utun", 1420)`, configured through `device.IpcSet`
(the same UAPI string pVPN's Stealth path builds). The interface gets
`10.2.0.2/32` with peer address `10.2.0.1`.

### 8.2 Routes

1. Record the current default gateway and interface.
2. Add a host route to the Proton server IP through that gateway. This prevents
   loops for both UDP WireGuard and Stealth TCP/TLS.
3. Add `0.0.0.0/1` and `128.0.0.0/1` through the utun, which takes precedence over
   the default route without deleting it.
4. IPv6: add `::/1` and `8000::/1` as reject routes so no IPv6 leaves outside the
   tunnel. The tunnel is IPv4-only; the kill switch covers IPv6 as well when on.
5. On a network change (§8.5), move the server host route to the new gateway.
6. `Down()` removes exactly what was added.

Route changes use the `PF_ROUTE` routing socket (`golang.org/x/net/route`). The
route message builders are pure functions with unit tests.

### 8.3 DNS

The daemon writes `State:/Network/Service/pvpn/DNS` (ServerAddresses = `10.2.0.1`
or custom DNS, SearchOrder ahead of the primary service) and
`State:/Network/Service/pvpn/IPv4` through `scutil`, so the tunnel becomes the
primary resolver. Removing the keys restores the previous resolver. A reboot
clears them automatically (D6). The scutil command text is generated by a pure
function with unit tests.

### 8.4 Kill switch

The rules are loaded into anchor `com.apple/250.pvpn` with `pfctl -a … -f -`, and pf
is enabled with `pfctl -E`, keeping the returned token. `Disable()` flushes the
anchor and releases the token with `pfctl -X <token>`. The ruleset:

- pass on `lo0`;
- pass on the active utun;
- pass DHCP (UDP 67/68) and IPv6 router and neighbour discovery on physical
  interfaces;
- pass to the Proton server IP and port (UDP, or TCP 443 for Stealth);
- pass to the resolved Proton API IPs (`RefreshAPIIPs` updates them), so
  reconnection and certificate refresh work while blocked;
- pass to RFC 1918 (`10/8`, `172.16/12`, `192.168/16`) and link-local ranges.
  pVPN's nftables kill switch always allows these ranges, with no setting
  (`internal/vpn/killswitch.go`), and macOS matches that;
- block everything else, IPv4 and IPv6.

The ruleset text is generated by a pure function with golden-file tests, mirroring
`buildRules` for nftables.

**Boot:** launchd starts `pvpnd` at load. With kill switch and auto-connect both
on, the daemon re-applies the pf rules before connecting. Unlike Linux, nothing
blocks traffic between boot and daemon start; this gap is documented in the
README.

### 8.5 Network change and wake

- **Network change:** read `RTM_ADD`, `RTM_DELETE`, `RTM_IFINFO` and `RTM_NEWADDR`
  from a `PF_ROUTE` socket, debounce them, and call the daemon's existing
  `onNetworkChange`.
- **Wake:** a goroutine ticks every 5 s and compares wall-clock elapsed time with
  monotonic elapsed time. A gap of more than 30 s means the machine slept, and it
  calls the existing `onSystemWake`. No cgo is needed.

### 8.6 Conflicts and cleanup

- Before connecting in tunnel mode, if any other `utun` interface carries a
  default-covering route (for example the Proton app or another VPN), refuse
  with: "Another VPN is active on utunN. Disconnect it, or use proxy mode."
- On daemon start with no active tunnel, remove any leftover pvpn routes, the pvpn
  scutil keys and the pvpn pf anchor, mirroring `CleanupIfNoTunnel`. An exception:
  if the kill switch was on and the last state was connected, the anchor stays
  (fail closed) until the user disconnects or turns the kill switch off.

## 9. Profiles (M3)

### 9.1 Schema

```toml
[[profile]]
name = "US P2P (proxy)"
target = "country:US"        # "fastest" | "country:CC" | "city:CC/City" | "server:NAME"
filters = ["p2p"]            # any of "p2p", "secure_core", "tor", "streaming"
mode = "proxy"               # "tunnel" | "proxy"; omitted = [connection] mode
protocol = "auto"            # "auto" | "wireguard" | "stealth"; omitted = global
netshield = 2                # omitted = global
port_forwarding = true       # omitted = global
killswitch = false           # tunnel mode only; ignored in proxy mode; omitted = global
```

`name` is required and unique; comparison is case-insensitive. Unknown keys and
invalid values are load errors that name the profile and the key.

### 9.2 Resolution

The target and filters become an `api.ServerFilter` (narrowed by country, city or
server name), and the existing `api.FindFastestServer(servers, filter, userTier)`
chooses the server. `server:NAME` connects to that
server if the tier allows it and it is online; otherwise it fails with a clear
reason. A free account resolving a profile with no reachable servers gets
"This profile needs a paid plan." The TUI marks such profiles.

### 9.3 Interfaces

- **IPC:** new commands `profiles.list`, `profiles.save` (create or replace by
  name) and `profiles.delete`; `connect` accepts `{"profile": "name"}`. The
  daemon validates and writes the config file (D8).
- **CLI:** `pvpnctl profiles`, `pvpnctl connect --profile NAME`.
- **TUI:** a Profiles tab that lists profiles and connects, edits or deletes them.
  The server list gains "save as profile", which pre-fills target, filters and
  current settings. Key bindings must not clash with pVPN's existing ones and are
  added to the README's key table.
- **Auto-connect:** a new `[connection] auto_connect_profile`. When set, boot
  auto-connect uses that profile; when empty, the existing behaviour applies.

## 10. Live stats (M3)

The daemon's existing stats broadcast gains fields; JSON additions are
backward-compatible:

| Field | Source |
|---|---|
| `rx_rate`, `tx_rate` (bytes/s) | Difference between successive `Stats()` samples, averaged over 3 samples |
| `latency_ms` | RTT of a DNS query for a fixed name to `10.2.0.1`, through the tunnel, every 10 s. Through the host stack in tunnel mode, through netstack in proxy mode |
| `exit_ip` | The connected server's exit IP from the server list. No external IP-lookup service is contacted |
| `mode` | `tunnel` or `proxy` |
| `proxy_socks5`, `proxy_http` | Listen addresses (proxy mode) |
| `proxy_active` | Number of open proxied connections (proxy mode) |

The status tab shows the rates, latency, exit IP and mode, plus the proxy section
in proxy mode. `pvpnctl status --json` exposes all of these fields.

## 11. Port forwarding in proxy mode (M4)

- A small NAT-PMP client (map and unmap, TCP and UDP, lifetime renewal) with an
  injectable UDP dialer. It reuses `PortForwarder`'s renewal and backoff logic by
  putting the transport behind an interface. Tunnel mode keeps using the host
  network.
- When port P is granted, the daemon listens inside the netstack on TCP P and UDP P
  and relays to `127.0.0.1:P` on the host. The user sets their client to listen on
  P, which is the same workflow as tunnel mode.
- If the external port changes on renewal, the relay moves to the new port and
  the status and `status --json` update.
- If nothing listens on `127.0.0.1:P`, inbound connections are closed and the
  status shows "nothing listening on 127.0.0.1:P".

## 12. Error handling (new cases)

| Situation | Behaviour |
|---|---|
| Proxy listen address in use | Connect fails with "127.0.0.1:1080 is already in use (proxy.socks5_listen)". No other port is tried |
| Non-loopback proxy address in config | Config load error naming the key |
| Another VPN active (tunnel mode, macOS) | Refused, as in §8.6 |
| Daemon crashed (macOS) | Startup cleanup, as in §8.6 |
| API rejects the client (HTTP 422 or app-version errors) | Shown as "Proton rejected this client version" with a pointer to update. The existing auto-heal in `appversion.go` still runs first |
| Profile invalid or unresolvable | Error names the profile and reason (§9) |
| NAT-PMP refused (plan or server without port forwarding) | Status shows "port forwarding unavailable on this server"; the connection stays up |

The existing reconnect, backoff, certificate rate-limit and init-retry behaviour
is unchanged.

## 13. Risks and verification gates

| Gate | When | Check | If it fails |
|---|---|---|---|
| G1 | Start of M1 | With proxy mode, certificate features and no local agent: (a) a NetShield-2 test domain is blocked through `10.2.0.1`; (b) NAT-PMP through the tunnel returns a port on a P2P server | Patch go-vpn-lib to accept a dialer (§7.4) |
| G2 | Start of M2 | A root launchd daemon can reach `10.2.0.1` and LAN addresses with no macOS Local Network prompt | Document the one-time approval, or adjust the service setup |
| G3 | Start of M2 | `pfctl -E` / `-X` tokens and the `com.apple/250.pvpn` anchor behave as in §8.4 on the current macOS | Fall back to a dedicated anchor added by the installer to `/etc/pf.conf`, backing up the original |

Other risks:

- Proton blocks or changes the API (§2.4). Mitigation: pVPN's existing canary
  workflow, which only runs on the upstream repo; the fork either enables it or
  relies on upstream.
- Upstream declines macOS. Mitigation: keep the fork rebased; M0 is kept as
  mechanical as possible to ease that.

## 14. Testing

- **CI:** the existing Linux job is unchanged (build, vet, `go test`, `-race`,
  `go mod tidy` check, golangci-lint). A new `macos-latest` job runs build, vet,
  and `go test ./...` for packages without Linux-only tests.
- **Pure-function golden tests:** the pf ruleset, routing-socket messages, scutil
  command text, and the launchd plist.
- **Proxy end-to-end (hermetic, both OSes, no root):** a test creates two
  wireguard-go devices on netstack, a client and a fake Proton server, connected
  in memory through wireguard-go's `conn/bindtest` channel bind. The server side runs TCP echo, a UDP echo and a DNS responder. Tests
  drive a real SOCKS5 client (`CONNECT`, `UDP ASSOCIATE`, domain names) and an HTTP
  client (`CONNECT` and plain) through `pvpnd`'s proxy code. They also cover the
  failure case: the tunnel down returns SOCKS5 `0x01` and HTTP 502.
- **NAT-PMP relay (M4):** the same harness, plus a fake NAT-PMP gateway on the
  server side.
- **Profiles:** parsing, validation errors and resolution, against a fixture
  server list that includes free-tier and offline servers.
- **Stats:** rate averaging and the latency probe against the fake DNS responder.
- **Manual checklist per milestone on macOS, with a real Proton account:**
  connect and disconnect in both modes; DNS and IPv6 leak checks; kill switch
  with Wi-Fi off and with `pvpnd` killed; sleep and wake; switching Wi-Fi
  networks; Stealth; port forwarding with a torrent client; reboot with
  auto-connect. Checking a free account is optional and needs a separate free
  login.

## 15. Repository and upstream plan

1. Fork `YourDoritos/pVPN` to the user's GitHub account, and add it as `origin`
   in this clone (upstream becomes `upstream`). This needs the user's approval.
2. Before M0, open an issue on pVPN that proposes the platform layer, macOS
   support, proxy mode and profiles, and asks whether the maintainer wants them
   upstream. The text is drafted for the user's approval before posting.
3. One feature branch per milestone, with PRs to the fork. Upstream PRs follow the
   maintainer's answer, M0 first.
4. pVPN's names (`pvpn`, `pvpnd`, `pvpnctl`), license and credits are kept.

## 16. Later (out of scope)

- Per-app isolation on Linux (network namespaces, `pvpnctl exec`).
- ProxyBridge integration on macOS (profiles that write ProxyBridge rules).
- Running a full tunnel and a proxy at once.
- Closing the macOS boot-time kill switch gap.
