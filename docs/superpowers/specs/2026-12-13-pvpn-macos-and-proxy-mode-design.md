# pVPN: macOS support, proxy mode and profiles — design

**Date:** 2026-12-13
**Status:** Approved in brainstorming; revised after spec review; awaiting user review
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
load and Tor/Streaming/P2P/Secure Core filters, WireGuard and Stealth protocols with
"smart" fallback, certificate reuse (7-day certificates), kill switch (nftables,
including pre-boot rules), NetShield, VPN Accelerator, Moderate NAT, NAT-PMP port
forwarding with renewal, auto-connect and reconnection. That is about 17,000 lines
of Go with 25 test files. An `api.CertRefresher` type exists but nothing uses it, so
plans must not assume background certificate rotation.

### 2.2 What in pVPN is Linux-specific

A `GOOS=darwin` build fails first in `internal/stealth/tlsbind.go`
(`syscall.SO_MARK`). After that, it fails in `internal/vpn`: `cleanup.go`,
`routes.go`, and `connection.go` (netlink rules and `unix.RTN_*` / `RTPROT_*` /
`FAMILY_V4` constants). Then `internal/daemon/netmon.go` fails (netlink
subscriptions, `unix.IFF_LOWER_UP`, `RTM_DELLINK`). Other Linux-only behaviour
compiles but fails at runtime:

| Area | Files | Linux mechanism |
|---|---|---|
| Session encryption key | `internal/api/session.go` (`deriveKey`) | Argon2id over `/etc/machine-id`; called by `NewSessionStore` from `cmd/pvpnd` and `cmd/pvpn` |
| Kernel WireGuard | `internal/vpn/wireguard.go` | netlink + wgctrl |
| Userspace WireGuard (Stealth) | `internal/stealth/stealth.go`, `tlsbind.go` | wireguard-go on Linux TUN, `SO_MARK`, MTU 1320 |
| Routing | `internal/vpn/routes.go`, `cleanup.go` | netlink policy routing with fwmark |
| Default-route checks | `internal/vpn/connection.go` (`hasDefaultRoute`, `WaitForDefaultRoute`) | netlink. Gates every connect (`daemon.doConnect`) and reconnect (`waitForNetwork`) |
| Kill switch | `internal/vpn/killswitch.go` (incl. `VerifyKillSwitch`), `preboot.go`, inline `nft delete table` in `connection.go` (step 0) | nftables, systemd pre-boot unit, state under hardcoded `/var/lib/pvpn` |
| Hardening | `internal/vpn/sysctl.go` | writes `/proc/sys/...`; applied in every `doConnect` |
| DNS | `internal/network/*` | `DNSBackend` interface. `DetectBackend()` falls back to `DirectBackend` (writes `/etc/resolv.conf`); called by `daemon.doConnect` and by `ForceCleanup` |
| Cleanup | `internal/vpn/cleanup.go` | `ForceCleanup` runs at daemon start and stop; `CleanupIfNoTunnel` is used by the standalone TUI only |
| Network and sleep events | `internal/daemon/netmon.go`, `sleep.go` | netlink, logind over D-Bus |
| Service install | `install.sh`, `dist/*.service` | systemd, `groupadd` |
| Paths | `internal/config/paths.go`, `internal/ipc/protocol.go`, `internal/vpn/preboot.go` | `/etc/pvpn`, `/var/lib/pvpn`, `/run/pvpn/pvpn.sock` |

Apart from `session.go`'s key derivation, `internal/api` and the TUI have no Linux
dependencies. The TUI also has a **standalone mode**: `tryConnect` falls back to
`connectToServer`, which builds a `vpn.Connection` itself when no daemon is
reachable. `DNSBackend` is the only existing platform interface.

### 2.3 Libraries and licensing

- `github.com/ProtonMail/go-srp` (MIT) handles login.
- `github.com/ProtonVPN/go-vpn-lib` (GPL-3.0) provides Ed25519 keys and the "local
  agent", a TLS session to `10.2.0.1:65432`. pVPN uses it to set features on a live
  connection, including Secure Core's `bouncing` (entry country) and `jail`
  (`DefaultFeatures` in `internal/vpn/localagent.go`). Its dialer is hardcoded
  (`net.Dialer` in `localAgent/socket.go`), so it can only connect through the host
  network stack.
- `golang.zx2c4.com/wireguard` (the pinned version) includes `tun/netstack` (gVisor,
  with `Net.DialContext`) and `conn/bindtest`. Both build on darwin and Linux with
  Go 1.26.12.
- `github.com/jackpal/go-nat-pmp` dials with `net.DialUDP` and does not export its
  transport hook.
- pVPN is GPL-3.0, so this project is GPL-3.0.

### 2.4 Proton API identity

Proton publishes no API for third-party clients. pVPN sends
`x-pm-appversion: linux-vpn@<version>` (`internal/api/appversion.go`) and recovers
from API code 5003 (`CodeAppVersionUnsupported`) by fetching the current version
from Proton's `python-proton-vpn-api-core` repo. The macOS build keeps **exactly
the same** identity headers as the Linux build, so this fork adds no new risk.
Proton may still block or change the API; that risk exists upstream too.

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
- Standalone (daemon-less) TUI mode on macOS. Proxy mode and profiles are
  daemon-only on both OSes. Standalone mode keeps working on Linux in tunnel mode.
- Live feature changes on an active connection. As today, feature changes apply on
  the next connect.
- Windows.
- Changing pVPN's Proton API identity.

## 4. Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | Fork pVPN rather than start a new project | Reuses working code for the most fragile part, Proton's undocumented API |
| D2 | One connection at a time, `mode = tunnel \| proxy` | Two connections would cost two Proton sessions and create a tunnel inside a tunnel |
| D3 | Proxy mode ships before the macOS full tunnel | Smaller, useful sooner, and cannot break host networking |
| D4 | Proxy mode sets features through the certificate, not the local agent | The local agent can only dial through the host stack (§2.3). Proton's downloadable WireGuard configs work this way. Gate G1 (§13) checks NetShield, port forwarding and Secure Core |
| D5 | Proxy listeners bind to loopback only | No exposure to the LAN |
| D6 | macOS DNS goes through `scutil` (dynamic store), not `networksetup` | Changes live in memory and vanish on reboot or crash; no persisted network preferences to restore |
| D7 | macOS kill switch uses a pf anchor under `com.apple/`, with a `pfctl -E` reference token | Apple's default `pf.conf` already loads `com.apple/*`, so no system file is edited. The token avoids disabling pf for other users |
| D8 | Profiles live in `config.toml` and are edited the way pVPN edits other settings: the TUI writes the file (`Reload` → change → `Save`; the file is `root:pvpn 0660`) and the daemon re-reads it before each connect (it already calls `cfg.Reload()`) | Follows the existing pattern; no new IPC commands |
| D9 | Same identity headers on every OS | §2.4 |
| D10 | Protocol values stay `smart \| wireguard \| stealth` everywhere, including profiles | Matches existing config, IPC and `pvpnctl` |
| D11 | macOS kill switch persistence mirrors Linux: a `killswitch.state` marker plus pinned `api-ips.txt` | Same semantics on both OSes; the kill switch survives restarts whenever the marker exists |
| D12 | Config validation for new sections is lenient: invalid profiles are skipped with a warning; invalid proxy addresses fail the proxy connect | A strict `config.Load` would stop `pvpnd` (crash loop under launchd KeepAlive) and `pvpn` from starting |

## 5. Milestones

Each milestone ends with CI green on Linux and macOS and a usable result. Each gets
its own implementation plan.

| # | Scope | Result |
|---|---|---|
| M0 | Platform layer (§6.2). Move every item in §2.2's table behind interfaces or per-OS functions in build-tagged files, with no Linux behaviour change. Darwin implementations are stubs returning `ErrUnsupported` unless M1 needs them. Rename tests that need Linux to `*_linux_test.go`. Add a macOS CI job (§14). The macOS build is expected to break in several packages until the move is complete; a green macOS job is M0's exit criterion, not an early step. | Builds and unit-tests on macOS; Linux unchanged; all existing tests pass |
| M1 | Proxy mode on both OSes (§7), with its entry points (§6.3). The macOS pieces the daemon needs to run: session key from `kern.uuid` (§6.5), a real darwin `hasDefaultRoute`/`WaitForDefaultRoute` using the routing table, no-op darwin `ForceCleanup` and sysctl hardening, no DNS backend detection in proxy mode, paths, the `pvpn` group, IPC socket, launchd install and log file (§6.4). | Usable on macOS through SOCKS5 and HTTP |
| M2 | macOS full tunnel (§8): utun, routes, DNS, IPv6 blocking, pf kill switch, network-change and wake handling, Stealth, conflict detection, cleanup. NAT-PMP port forwarding in tunnel mode (existing code, unchanged). | Replaces the Proton app on macOS |
| M3 | Profiles (§9), live stats (§10) and `pvpnctl status --json` on both OSes | One-key connect; richer status tab |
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
unchanged from pVPN. The Linux standalone TUI path (§2.2) is kept working in tunnel
mode.

### 6.2 Platform layer (M0)

`vpn.Connection` keeps its orchestration (connect, smart fallback, reconnect with
backoff, certificate reuse, local agent, port forwarding, state and events). It
reaches OS-specific behaviour only through these interfaces, which are built per
OS from `*_linux.go` and `*_darwin.go` files:

```go
// Tunnel is a WireGuard device: kernel, userspace on an OS TUN, or userspace on netstack.
type Tunnel interface {
    Up(cfg *TunnelConfig) error   // keys, peer, endpoint, address, MTU, optional Stealth bind
    Down() error
    Stats() (*PeerStats, error)   // rx/tx bytes, last handshake
    InterfaceName() string        // known only after Up; "" for netstack
}

// Router steers host traffic into a Tunnel without routing loops (tunnel mode only).
type Router interface {
    Up(tunnelIf string, serverIP net.IP) error
    Down() error
    RefreshLAN()                  // existing LAN-snapshot behaviour on Linux; gateway follow on macOS
}

// KillSwitch blocks non-tunnel traffic (tunnel mode only).
type KillSwitchConfig struct {
    TunnelIf string     // "" before the tunnel exists. Linux uses its fixed name ("pvpn0") regardless
    ServerIP net.IP
    APIIPs   []net.IP
}
type KillSwitch interface {
    Enable(cfg KillSwitchConfig) error // idempotent; calling again with new values updates the rules
    Disable() error
    IsEnabled() bool
    Verify() error                     // replaces VerifyKillSwitch
}

// NetEvents reports network changes and wake from sleep to the daemon.
type NetEvents interface {
    Start(onNetworkChange, onWake func()) error
    Stop()
}

// network.DNSBackend: existing interface, unchanged. New darwin implementation in M2.
```

The connect flow enables the kill switch at step 0 with `TunnelIf` empty (shielding
the handshake, as today). Once `Tunnel.Up` returns, it calls `Enable` again with
the interface name. On Linux the second call changes nothing, because the rules
already match `pvpn0` by name. The existing `RefreshAPIIPs` becomes an `Enable`
call with new `APIIPs`.

These platform helpers become per-OS functions: `hasDefaultRoute`,
`WaitForDefaultRoute`, `ForceCleanup`, `CleanupIfNoTunnel`, the pre-boot kill switch
writers, the inline `nft delete table` (moved into the Linux `KillSwitch`'s
"clear leftover rules" path), the sysctl hardener, `network.DetectBackend`, and the
session key source (§6.5). `TLSBind.SetMark` is a no-op on darwin; on macOS the host
route to the server prevents loops (§8.2).

Implementations:

| Interface | Linux | macOS |
|---|---|---|
| Tunnel (WireGuard) | kernel via netlink and wgctrl (existing) | wireguard-go on utun, MTU 1420 |
| Tunnel (Stealth) | wireguard-go on TUN with TLSBind (existing), MTU 1320 | wireguard-go on utun with TLSBind, MTU 1320 |
| Tunnel (proxy) | wireguard-go on netstack (shared), MTU 1420, or 1320 with Stealth | same |
| Router | policy routing with fwmark (existing) | §8.2 |
| KillSwitch | nftables (existing) | pf anchor (§8.4) |
| DNSBackend | NM / resolved / resolv.conf (existing) | `scutil` (§8.3) |
| NetEvents | netlink + logind (existing) | `PF_ROUTE` socket + clock-jump wake detection (§8.5) |

M0 refactors only. Linux keeps exactly its current behaviour, which the existing
tests and CI check.

### 6.3 Connection modes and entry points

Mode is a connection attribute: `tunnel` (the default) or `proxy`.

- **tunnel**: as today. Kill switch at step 0 if enabled, sysctl hardening, Tunnel,
  Router, DNS, local agent, optional port forwarding.
- **proxy**: netstack Tunnel and proxy listeners (§7). No Router, no DNS backend
  (`DetectBackend` is not called), no sysctl hardening and no KillSwitch. When a
  proxy connection starts, any active kill switch rules and the `killswitch.state`
  marker are removed, including Linux pre-boot rules, because they would block all
  of the host's non-proxied traffic. The status shows "kill switch: n/a in proxy
  mode".

Entry points, all in **M1**:

- **Config:** `[connection] mode = "tunnel" | "proxy"`, the default for new connects.
- **IPC:** `ConnectParams` gains `Mode string` (`json:"mode,omitempty"`). Empty means
  the config default.
- **CLI:** `pvpnctl connect --mode proxy|tunnel` (alongside the existing server and
  `--protocol` arguments).
- **TUI:** the Settings tab gains "Connection mode: Tunnel / Proxy", which writes
  `[connection] mode`. Connecting from the server list uses it. The status tab shows
  the mode, and in proxy mode a proxy section with the SOCKS5 and HTTP addresses and
  the `socks5h://` hint (§7.3).
- **IPC status** gains `mode`, `proxy_socks5` and `proxy_http` in M1. The other new
  stats fields arrive in M3 (§10).

### 6.4 Paths, service and logs per OS

| Item | Linux (unchanged) | macOS |
|---|---|---|
| Config dir (`config.ConfigDir`) | `/etc/pvpn` | `/Library/Application Support/pvpn` |
| Data dir (`config.DataDir`): `session.enc`, `killswitch.state`, `api-ips.txt` | `/var/lib/pvpn` (+ `preboot.nft`) | `/Library/Application Support/pvpn` |
| IPC socket | `/run/pvpn/pvpn.sock` (root:pvpn 0660) | `/var/run/pvpn/pvpn.sock` (root:pvpn 0660) |
| Group | `groupadd -r pvpn`, user added | `dseditgroup -o create pvpn`, user added |
| Service | `pvpnd.service` (systemd) | `/Library/LaunchDaemons/com.github.yourdoritos.pvpnd.plist` (RunAtLoad, KeepAlive) |
| Logs | journald | `StandardErrorPath` / `StandardOutPath` = `/Library/Logs/pvpn/pvpnd.log` |
| Binaries | `/usr/local/bin` | `/usr/local/bin` |

`preboot.go` switches from its hardcoded `/var/lib/pvpn` to `config.DataDir()`; on
Linux the value is unchanged. `install.sh` and `uninstall.sh` gain a macOS branch.
Release CI adds `darwin/arm64` and `darwin/amd64` binaries.

### 6.5 Session key on macOS

`deriveKey` takes its machine identifier from a per-OS function: `/etc/machine-id`
on Linux (unchanged) and the `kern.uuid` sysctl on macOS (`unix.Sysctl`, no cgo).
The Argon2id derivation and file format are unchanged.

## 7. Proxy mode (M1)

### 7.1 Tunnel

The daemon creates a wireguard-go device on
`tun/netstack.CreateNetTUN([10.2.0.2], [10.2.0.1 or custom DNS], mtu)`, where `mtu` is
1420 for WireGuard and 1320 (`stealth.DefaultMTU`) for Stealth. Keys, peer, endpoint
and the Stealth option are the same as tunnel mode; Stealth only replaces the outer
transport (`conn.Bind`), so it works unchanged. `Stats()` reads the device's UAPI
output, as `StealthManager.Stats` does today.

### 7.2 Listeners

Configuration (new `[proxy]` section):

```toml
[proxy]
socks5_listen = "127.0.0.1:1080"
http_listen   = "127.0.0.1:3128"   # empty string disables the HTTP proxy
```

Addresses must be loopback. A non-loopback address fails the proxy connect, with an
error naming the key (D12).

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

NetShield level, VPN Accelerator (`SplitTCP`), Moderate NAT (`RandomNAT =
!ModerateNAT`, as today) and port forwarding are requested in the certificate
(`api.CertificateFeatures`). The local agent is not started in proxy mode. Secure
Core's `bouncing` is normally sent only through the local agent, so whether Secure
Core servers exit correctly in proxy mode is part of G1. If any G1 check fails, the
fallback is a minimal `replace` of go-vpn-lib whose local agent accepts a dialer
(the netstack's), offered to Proton upstream. With it, proxy mode runs the local
agent exactly as tunnel mode does.

### 7.5 "Connected" and smart fallback

Without the local agent, a proxy connection counts as **connected** when both of
these happen:

1. the device's UAPI `last_handshake_time_sec` is non-zero; and
2. a DNS query for a fixed name, sent through the netstack to the tunnel DNS server,
   is answered.

The DNS probe also starts the handshake, so no extra trigger is needed. In `smart`
mode this check replaces `la.WaitConnected` with the same 5-second window. On
timeout, proxy mode falls back from WireGuard to Stealth, exactly as tunnel mode
does. With an explicit protocol, the existing connect timeout applies.

### 7.6 Failure behaviour

If the tunnel is down or reconnecting, proxy requests fail: the SOCKS5 reply is
`0x01` (general failure) and HTTP returns `502`. Nothing falls back to direct.
Reconnection uses the existing `monitorConnection` and `doReconnect` logic, with
§7.5's check for success. Listeners stay bound while reconnecting and close on
disconnect.

## 8. macOS full tunnel (M2)

### 8.1 Tunnel

wireguard-go on `tun.CreateTUN("utun", mtu)` (1420, or 1320 for Stealth), configured
through `device.IpcSet` (the same UAPI string pVPN's Stealth path builds). The
interface gets `10.2.0.2/32` with peer address `10.2.0.1`. Its name (`utunN`) is
known only after creation and is passed to the kill switch (§6.2).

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

The daemon writes `State:/Network/Service/pvpn/IPv4` (with `OverridePrimary = 1`,
the tunnel address and router `10.2.0.1`) and `State:/Network/Service/pvpn/DNS`
(ServerAddresses = `10.2.0.1` or custom DNS) through `scutil`. This makes the pvpn
service the primary service and its resolver the default one, rather than a scoped
resolver. Removing the keys restores the previous resolver, and a reboot clears them
automatically (D6). The scutil command text is generated by a pure function with
unit tests. G2 checks that the resolver really becomes the default.

### 8.4 Kill switch

The rules are loaded into anchor `com.apple/250.pvpn` with `pfctl -a … -f -`, and pf
is enabled with `pfctl -E`, keeping the returned token. `Disable()` flushes the
anchor and releases the token with `pfctl -X <token>`. The ruleset mirrors pVPN's
nftables output chain (`buildRules` in `internal/vpn/killswitch.go`):

- pass out on `lo0`;
- pass out on the tunnel interface (once `TunnelIf` is known);
- pass out to the Proton server IP (any port, as on Linux);
- pass out to the pinned Proton API IPs, so reconnection and certificate refresh
  work while blocked;
- pass out to `10.0.0.0/8`, `172.16.0.0/12` and `192.168.0.0/16` (LAN, as on Linux);
- pass out UDP to ports 67 and 68 (DHCP), and UDP to `fe80::/10` ports 546 and 547
  (DHCPv6), as on Linux;
- block everything else, IPv4 and IPv6.

Connections that existed before the kill switch went up must not keep flowing. This
mirrors pVPN's F-2 fix, which deliberately has no "established" exemption. pf keeps
state, so on enable the daemon also kills existing pf states that aren't on the
tunnel. G3 validates the exact method. pVPN's separate forward chain (for
containers) has no macOS equivalent to add: Docker Desktop's traffic leaves from
host processes and is covered by the outbound rules.

The ruleset text is generated by a pure function with golden-file tests, mirroring
`buildRules`.

**Persistence (D11):** enabling writes `killswitch.state` and `api-ips.txt` in the
data dir; disabling removes the marker. When `pvpnd` starts, if the marker exists,
it re-applies the pf rules using the pinned API IPs, whether or not auto-connect is
on. This matches Linux, where the pre-boot unit loads the rules whenever the marker
exists. Unlike Linux, nothing blocks traffic between boot and `pvpnd` starting
under launchd; this gap is documented in the README.

### 8.5 Network change and wake

- **Network change:** read `RTM_ADD`, `RTM_DELETE`, `RTM_IFINFO` and `RTM_NEWADDR`
  from a `PF_ROUTE` socket, ignore messages whose `rtm_pid` is the daemon's own (its
  own route changes would otherwise loop), debounce, and call the daemon's existing
  `onNetworkChange`.
- **Wake:** a goroutine ticks every 5 s and compares wall-clock elapsed time with
  monotonic elapsed time. A gap of more than 30 s means the machine slept, and it
  calls the existing `onSystemWake`. No cgo is needed.

### 8.6 Conflicts and cleanup

- Before connecting in tunnel mode, if any other `utun` interface carries a
  default-covering route (for example the Proton app or another VPN), refuse
  with: "Another VPN is active on utunN. Disconnect it, or use proxy mode."
- The darwin `ForceCleanup`, which runs at daemon start and stop as on Linux, removes
  leftover pvpn routes and the pvpn `scutil` keys. It flushes the pvpn pf anchor
  only when `killswitch.state` is absent. With the marker present, the rules stay
  (fail closed, §8.4).

## 9. Profiles (M3)

### 9.1 Schema

```toml
[[profile]]
name = "US P2P (proxy)"
target = "country:US"        # "fastest" | "country:CC" | "city:CC/City" | "server:NAME"
filters = ["p2p"]            # any of "p2p", "secure_core", "tor", "streaming"
mode = "proxy"               # "tunnel" | "proxy"; omitted = [connection] mode
protocol = "smart"           # "smart" | "wireguard" | "stealth"; omitted = global
netshield = 2                # omitted = global
port_forwarding = true       # omitted = global
killswitch = false           # tunnel mode only; ignored in proxy mode; omitted = global
```

`name` is required and unique; comparison is case-insensitive. A profile with a
missing name, a duplicate name, an unknown key or an invalid value is skipped. The
warning names the profile and the key, appears in the daemon log, the TUI Profiles
tab and `pvpnctl profiles`, and never prevents startup (D12). `Config.Save` must
round-trip `[[profile]]` and `[proxy]` unchanged; the plan includes a test for this.

Note for the plan: pVPN's `config.Load` uses BurntSushi/toml's struct `Decode`,
which fails the whole file on any type mismatch and drops unknown sections. A naive
`[]ProfileConfig` struct field would therefore violate D12 — one malformed profile
would stop startup, and unknown keys would be lost on `Save`. The new sections are
instead decoded leniently: each profile as a `toml.Primitive` validated on its own,
with `MetaData.Undecoded()` for unknown-key detection. The round-trip and
skip-with-warning tests cover this.

### 9.2 Resolution

- `fastest` and `country:CC` with filters: build an `api.ServerFilter` (country and
  feature flags) and call the existing `api.FindFastestServer(servers, filter,
  userTier)`.
- `city:CC/City`: the same, applied to servers whose `LogicalServer.City` matches
  (case-insensitive, exact) after the country filter. `ServerFilter` has no city
  field, and `SearchQuery` is fuzzy, so it isn't used.
- `server:NAME`: look the server up with the existing `api.FindServerByName` (a
  name-only match), then the resolver checks it with `IsOnline()` and
  `EffectiveTier()` and fails with a clear reason if it is offline or above the
  user's tier.
- If nothing matches, the resolver runs a second pass ignoring tier. A match there
  means "This profile needs a paid plan"; otherwise the result is "No online server
  matches this profile". The TUI marks profiles that need a paid plan.

### 9.3 Interfaces

- **IPC:** `ConnectParams` gains `Profile string` (`json:"profile,omitempty"`). The
  daemon re-reads the config (it already calls `cfg.Reload()` before connecting) and
  resolves the profile. No other IPC commands are added.
- **CLI:** `pvpnctl profiles` reads the config (group-readable) and lists profiles
  and warnings. `pvpnctl connect --profile NAME`.
- **TUI:** a Profiles tab that lists profiles and connects, edits or deletes them,
  writing `config.toml` like the other settings (D8). The server list gains "save as
  profile", which pre-fills target, filters and current settings. Key bindings must
  not clash with pVPN's existing ones and are added to the README's key table.
- **Auto-connect:** a new `[connection] auto_connect_profile`. When set, boot
  auto-connect uses that profile; when empty, the existing behaviour applies.

## 10. Live stats (M3)

The daemon's existing stats broadcast gains fields; JSON additions are
backward-compatible. (`mode`, `proxy_socks5` and `proxy_http` arrive in M1, §6.3.)

| Field | Source |
|---|---|
| `rx_rate`, `tx_rate` (bytes/s) | Difference between successive `Stats()` samples, averaged over 3 samples |
| `latency_ms` | RTT of a DNS query for a fixed name to the tunnel DNS server, every 10 s. Through the host stack in tunnel mode, through netstack in proxy mode |
| `exit_ip` | The connected server's exit IP from the server list. No external IP-lookup service is contacted |
| `proxy_active` | Number of open proxied connections (proxy mode) |

The status tab shows the rates, latency and exit IP. A new `pvpnctl status --json`
flag (today there is only `--format waybar`) prints the full status, including
every field above.

## 11. Port forwarding in proxy mode (M4)

- A small NAT-PMP client (map and unmap, TCP and UDP, lifetime renewal) with an
  injectable UDP dialer. It reuses `PortForwarder`'s renewal and backoff logic by
  putting the transport behind an interface. Tunnel mode keeps using the host
  network.
- When port P is granted, the daemon listens inside the netstack on TCP P and UDP P
  and relays to `127.0.0.1:P` on the host. The user sets their client to listen on
  P, which is the same workflow as tunnel mode.
- **TCP:** each inbound connection becomes a new host connection to `127.0.0.1:P`.
  The host app sees every inbound peer as `127.0.0.1`. Torrent clients often allow
  one connection per IP by default, so the README and the status hint say to enable
  "allow multiple connections from the same IP" (qBittorrent has this setting).
- **UDP:** the relay keeps one host-side UDP socket per remote peer address (a NAT
  table with a 60-second idle timeout), so replies from `127.0.0.1:P` go back to the
  right peer.
- If the external port changes on renewal, the relay moves to the new port and
  the status and `status --json` update.
- If nothing listens on `127.0.0.1:P`, inbound TCP connections are closed and the
  status shows "nothing listening on 127.0.0.1:P".

## 12. Error handling (new cases)

| Situation | Behaviour |
|---|---|
| Proxy listen address in use | Connect fails with "127.0.0.1:1080 is already in use (proxy.socks5_listen)". No other port is tried |
| Non-loopback proxy address in config | Proxy connect fails with an error naming the key (D12) |
| Invalid profile | Skipped with a warning (§9.1) |
| Another VPN active (tunnel mode, macOS) | Refused, as in §8.6 |
| Daemon crashed (macOS) | `ForceCleanup` at next start (§8.6) |
| API rejects the client version (API code 5003 `CodeAppVersionUnsupported`, after the existing auto-heal in `appversion.go` fails) | Shown as "Proton rejected this client version; update pvpn". Other HTTP 422 responses (wrong password, wrong 2FA code, and so on) keep their current messages |
| Profile unresolvable | Error names the profile and reason (§9.2) |
| NAT-PMP refused (plan or server without port forwarding) | Status shows "port forwarding unavailable on this server"; the connection stays up |

The existing reconnect, backoff and init-retry behaviour is unchanged.

## 13. Risks and verification gates

| Gate | When | Check | If it fails |
|---|---|---|---|
| G1 | Start of M1 | With proxy mode, certificate features and no local agent: (a) a NetShield-2 test domain is blocked through `10.2.0.1`; (b) NAT-PMP through the tunnel returns a port on a P2P server; (c) on a Secure Core server, the exit IP seen by an external echo request equals the server's listed exit IP | go-vpn-lib dialer patch (§7.4) |
| G2 | Start of M2 | A root launchd daemon can reach `10.2.0.1` and LAN addresses with no macOS Local Network prompt; and the `scutil` keys in §8.3 make the tunnel resolver the default (`scutil --dns` shows it first, and `dig` with no server uses it) | Document the one-time approval; adjust the `scutil` keys |
| G3 | Start of M2 | `pfctl -E` / `-X` tokens and the `com.apple/250.pvpn` anchor behave as in §8.4 on the current macOS, and killing non-tunnel states stops a pre-existing TCP connection | Fall back to a dedicated anchor added by the installer to `/etc/pf.conf`, backing up the original |

G1(c) is the only check that contacts a third-party service, and it is a one-off
manual check, not product behaviour.

Other risks:

- Proton blocks or changes the API (§2.4). Mitigation: pVPN's existing canary
  workflow, which only runs on the upstream repo; the fork either enables it or
  relies on upstream.
- Upstream declines macOS. Mitigation: keep the fork rebased; M0 is kept as
  mechanical as possible to ease that.

## 14. Testing

- **CI:** the existing Linux job is unchanged (build, vet, `go test`, `-race`,
  `go mod tidy` check, golangci-lint, govulncheck). A new `macos-latest` job runs
  build, vet, `go test ./...` and `-race`. Tests that need Linux are renamed
  `*_linux_test.go` in M0, so `go test ./...` works on both OSes.
- **Pure-function golden tests:** the pf ruleset, routing-socket messages, scutil
  command text, and the launchd plist.
- **Proxy end-to-end (hermetic, both OSes, no root):** a test creates two
  wireguard-go devices on netstack, a client and a fake Proton server, connected in
  memory through wireguard-go's `conn/bindtest` channel bind. The server side runs
  TCP echo, a UDP echo and a DNS responder. Tests drive a real SOCKS5 client
  (`CONNECT`, `UDP ASSOCIATE`, domain names) and an HTTP client (`CONNECT` and
  plain) through `pvpnd`'s proxy code. They also cover §7.5's connected check, and
  the failure case: the tunnel down returns SOCKS5 `0x01` and HTTP 502.
- **NAT-PMP relay (M4):** the same harness, plus a fake NAT-PMP gateway on the
  server side, multiple inbound TCP peers and UDP peer mapping.
- **Profiles:** parsing, skip-with-warning cases, `Save` round-trip, and resolution
  (including the paid-plan second pass), against a fixture server list that
  includes free-tier and offline servers.
- **Session key:** the darwin `kern.uuid` source, plus the Linux path unchanged.
- **Stats:** rate averaging and the latency probe against the fake DNS responder.
- **Manual checklist per milestone on macOS, with a real Proton account:**
  connect and disconnect in both modes; DNS and IPv6 leak checks; kill switch
  with Wi-Fi off and with `pvpnd` killed; sleep and wake; switching Wi-Fi
  networks; Stealth and smart fallback; port forwarding with a torrent client;
  reboot with auto-connect and with the kill switch marker. Checking a free
  account is optional and needs a separate free login.

## 15. Repository and upstream plan

1. Done: fork at `pmcb87/pVPN`; this clone has `origin` = fork and `upstream` =
   `YourDoritos/pVPN`.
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
- Live feature changes on an active connection.
