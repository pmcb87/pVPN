# pVPN

A fast, lightweight **Proton VPN client for Linux and macOS** with a terminal UI. Written in Go.

Daemon-based architecture — the VPN stays connected when you close the TUI. Works with **NetworkManager**, **systemd-networkd + iwd**, or bare setups — auto-detects your network stack.

Two connection modes: a **system-wide tunnel** (Linux and macOS) and a **local SOCKS5/HTTP proxy** (Linux and macOS) that sends only the apps you point at it through the VPN. See [Platform support](#platform-support).

Unlike the official Proton VPN Linux app, pVPN:
- **Doesn't require NetworkManager** — works on any network setup
- **Supports Stealth protocol** (WireGuard-over-TLS) — bypasses DPI and firewalls
- **Runs as a lightweight daemon** — no Electron, no Python, just Go binaries

## Screenshots

<p align="center">
  <img src="assets/tui-grid.png" alt="pVPN TUI — Status dashboard, Servers, Settings, Login"/>
</p>

<!-- NOTE: the Status image predates the richer Status dashboard (throughput
graph, latency sparkline, footer hotkey bar). tools/screenshot renders the
models through their exported entry points only, so it cannot populate the
graph/sparkline/footer headlessly — the Status shot needs recapturing on a real
terminal with a live daemon-mode connection. See todo.md (Richer TUI → Tier 1
follow-ups). -->

The Status tab is a live dashboard: a throughput graph (↓ download / ↑ upload),
a daemon-only latency sparkline, side-by-side Connection and Live panels, and a
persistent, state-aware footer hotkey bar (shown on every tab).

Everything the TUI does is also scriptable via `pvpnctl` — useful for
waybar, tmux status bars, cron jobs, or just CI smoke tests:

```console
$ pvpnctl status
Status:   Connected
Server:   DE#905
Country:  DE
IP:       194.126.177.218
Protocol: stealth
Mode:     tunnel
Duration: 1h 23m 4s
Upload:   128.4 MB
Download: 2.1 GB

$ pvpnctl servers DE | head -5
NAME           CC   LOAD  FEATURES
--------------------------------------------------
DE#1           DE     22%  P2P,Stream
DE#2           DE     31%  P2P
DE#905         DE     47%  P2P,Stream
```

## Features

- Daemon + client architecture (VPN persists when TUI closes)
- **Proxy mode** (Linux and macOS): local SOCKS5 + HTTP proxy backed by an in-process WireGuard tunnel — no routes, DNS or firewall changes on the host
- **macOS support** — runs as a launchd daemon. The native full tunnel is the default and is verified working on real hardware (see [macOS full tunnel](#macos-full-tunnel)); proxy mode remains available via `--mode proxy`
- Stealth protocol (WireGuard-over-TLS, bypasses DPI/firewalls)
- Smart protocol selection (auto-detect best protocol/port)
- Secure Core multi-hop (route through CH/IS/SE before exit)
- Server filters (Tor, Streaming, P2P, Secure Core toggles)
- **Profiles** — saved connection presets (target, filters, mode, protocol, ...) for one-key connect from the TUI or `pvpnctl connect --profile NAME`, plus optional auto-connect on daemon start. Works on Linux and macOS, in either connection mode
- **Live stats** — Rx/Tx rate, latency, your real IP and the VPN exit IP (both live-probed via Proton) and (proxy mode) active proxied connections on the Status tab and in `pvpnctl status --json`
- Port forwarding with automatic renewal (NAT-PMP) — in **both** tunnel and proxy mode; in proxy mode pVPN relays the inbound port to your local app on `127.0.0.1` (see [Port forwarding](#port-forwarding))
- Custom DNS (override Proton DNS via config)
- SRP authentication with 2FA
- Session persists across restarts (no re-login)
- Kill switch (nftables on Linux tunnel mode; pf on macOS tunnel mode)
- NetShield (ad/tracker/malware blocking)
- VPN Accelerator, Moderate NAT
- IPv6 leak prevention

## Requirements

**Required (Linux):**

- Linux kernel 5.6+ (WireGuard is built-in; older kernels need the
  `wireguard` module loaded — pVPN talks to it via netlink/`wgctrl`,
  no `wg-quick` binary needed). Proxy mode does not use the kernel
  WireGuard module; it runs WireGuard in userspace.
- `systemd` (for the bundled daemon unit)
- `x86_64` or `aarch64` (prebuilt binaries; other architectures can
  [build from source](#build-from-source))
- A Proton VPN account (Plus or higher unlocks the full server list)

**Required (macOS):**

- macOS with `launchd` (the installer registers a root LaunchDaemon)
- Apple silicon (`arm64`) or Intel (`amd64`)
- A Proton VPN account
- The full tunnel (the default) uses `utun`, `route`, `scutil` and `pfctl`,
  which ship with macOS. Proxy mode (`--mode proxy`) needs nothing else.

On both OSes the daemon (`pvpnd`) runs as `root`, even in proxy mode —
it owns the Proton session and the local proxy listeners. Proxy mode
itself needs no routing, DNS or firewall privileges because it touches
none of them; tunnel mode (Linux and macOS) does.

**Required only for specific features:**

- `nftables` (`nft` binary) — only if the kill switch is enabled
- A paid Proton plan with NAT-PMP — only for port forwarding

**DNS backend — any ONE of these is auto-detected at runtime:**

- NetworkManager (if running)
- `systemd-resolved` (if running)
- Direct `/etc/resolv.conf` management (fallback)

**NOT required** (unlike Proton's official Linux client):

- **NetworkManager** — pVPN works on NM-free setups: `systemd-networkd`,
  `netctl`, `dhcpcd`-only, `iwd`-only, bare-metal servers, LXC containers,
  etc. The official Proton app hard-requires NetworkManager; pVPN
  auto-detects whichever stack is present and picks the right backend.
- **Python, Electron, or any GUI stack** — pure Go binaries, ~15 MB total
- **`wg-quick` / `wireguard-tools` userspace** — the kernel interface
  is managed via netlink directly

In tunnel mode on Linux the daemon runs as `root` with `CAP_NET_ADMIN` to
create the WireGuard interface, set routes, and manage nftables rules. The
TUI and CLI run as your user and talk to the daemon over a Unix socket
guarded by the `pvpn` group.

## Platform support

| | Linux | macOS (this release) |
|---|---|---|
| **Tunnel mode** (system-wide VPN: routes, DNS, kill switch) | Yes — the default | **Yes — the default**, verified working on real hardware |
| **Proxy mode** (local SOCKS5/HTTP proxy) | Yes | Yes — opt-in via `--mode proxy` |
| Daemon service | systemd (`pvpnd.service`) | launchd (`com.pvpn.pvpnd`) |
| Kill switch | nftables (tunnel mode) | pf anchor (tunnel mode); n/a in proxy mode |

**macOS defaults to the full tunnel** (same as Linux). A fresh macOS config
uses `mode = "tunnel"`, so you do not need to pass `--mode`. The full tunnel
routes all IPv4 traffic through Proton, captures DNS, and enforces a `pf` kill
switch; see [macOS full tunnel](#macos-full-tunnel). If you prefer to protect
only specific apps, use `--mode proxy`. Details:
[docs/architecture.md](docs/architecture.md).

## Install

### One-liner (any Linux distro, or macOS)

`install.sh` detects the OS: on Linux it installs the systemd unit; on macOS it
installs the launchd daemon.

```bash
curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/install.sh | sudo bash
```

This fetches the latest prebuilt binaries from the GitHub release, verifies
checksums, installs the systemd unit, and creates a `pvpn` group so you can
talk to the daemon without `sudo`. Your user is added to the group
automatically — open a new shell (or run `newgrp pvpn`) to pick it up.

Pin a specific version:

```bash
PVPN_VERSION=v0.2.0 curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/install.sh | sudo -E bash
```

On **macOS** the same command downloads the `pvpn`, `pvpnd` and `pvpnctl`
`darwin-arm64` / `darwin-amd64` binaries for the release, verifies checksums,
installs `/Library/LaunchDaemons/com.pvpn.pvpnd.plist` and loads it. It needs
a release that actually publishes `*-darwin-*` assets; if there is none yet,
[build from source](#build-from-source). macOS needs no group setup: the daemon
uses the built-in `admin` group, so any admin user can use the client.

### AUR (Arch Linux)

```bash
yay -S pvpn-go
```

The daemon is enabled automatically and the `pvpn` group is created.

```bash
sudo usermod -aG pvpn $USER
# group changes do not apply to shells that are already open:
# open a new shell, or run: newgrp pvpn
pvpn
```

If `pvpn` exits with `permission denied` on `/etc/pvpn/config.toml`, the
group change has not taken effect in that shell yet.

> [!NOTE]
> The server list shows country flags as emoji. If they render as blank
> boxes, your terminal font has no flag coverage: install `noto-fonts-emoji`
> (or your distro's equivalent).

### NUR (Nix/NixOS)

First follow the setup instruction for the NUR [here](https://nur.nix-community.org/documentation/).

Then install using the NixOS module (recommended):
```nix
{
  imports = [
    inputs.nur.repos.claymorwan.nixosModules.pvpn
  ];

  programs.pvpn = {
    enable = true;
    # Add yourself to user in the pvpn group
    users = [
      "<username>"
    ];
  };
}
```

Alternatively, you can also add it to your package list (you will need to create and add yourself to the group manually):

```nix
{
  environment.systemPackages = with pkgs; [
    nur.repos.claymorwan.pvpn
  ];
}
```
> [!NOTE]
> Report Nix related issues [here](https://github.com/claymorwan/nurpkgs).

### Build from source

Requires Go 1.26+ (see `go.mod`).

```bash
git clone https://github.com/YourDoritos/pVPN.git
cd pVPN
sudo make install
sudo groupadd -r pvpn   # unprivileged IPC access
sudo usermod -aG pvpn $USER
sudo systemctl daemon-reload
sudo systemctl enable --now pvpnd
# open a new shell (or: newgrp pvpn)
pvpn
```

On macOS, `make build` produces the binaries but `make install` is
Linux/systemd-only; see [docs/usage.md](docs/usage.md#install) for the manual
steps.

### Uninstall

```bash
# One-liner, Linux or macOS (preserves config and session data by default;
# add --purge to wipe them: `... | sudo bash -s -- --purge`)
curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/uninstall.sh | sudo bash

# AUR
sudo pacman -Rns pvpn-go

# From source
sudo make uninstall
```

## Build

```bash
make build
```

Produces three binaries: `pvpnd` (daemon), `pvpn` (TUI), `pvpnctl` (CLI).

## Usage

```bash
# Start daemon (if not using systemd/launchd)
sudo pvpnd

# Open TUI (no sudo needed)
pvpn

# CLI usage
pvpnctl connect fastest                 # uses [connection] mode (default: tunnel on Linux and macOS)
pvpnctl connect DE --protocol stealth   # smart | wireguard | stealth
pvpnctl connect fastest --mode proxy    # tunnel | proxy
pvpnctl connect --profile work          # connect using a saved profile (see Profiles)
pvpnctl profiles                        # list configured profiles (and any skipped with a warning)
pvpnctl status
pvpnctl status --json                   # full status as JSON, incl. live stats
pvpnctl disconnect
```

`pvpnctl connect` takes a server name, a country code, or `fastest` (the
default), plus `--protocol` and `--mode`. `--profile NAME` connects with a
saved profile instead (it overrides the server/`--protocol`/`--mode`
arguments). Run `pvpnctl help` for the full list.

On first launch the TUI shows a login screen. After login, your session is saved and you go straight to the server list.

### Proxy mode

Proxy mode runs WireGuard inside the daemon and exposes it as local proxies.
Nothing on the host network changes — no routes, no system DNS, no kill
switch. Only apps you point at the proxy go through the VPN. This is the
default mode on macOS.

```bash
pvpnctl connect fastest --mode proxy
pvpnctl status
```

```console
$ pvpnctl status
Status:   Connected
Server:   DE#905
Country:  DE
IP:       194.126.177.218
Protocol: stealth
Mode:     proxy
Duration: 4m 12s
Upload:   1.3 MB
Download: 18.9 MB

Proxy:
  SOCKS5: 127.0.0.1:1080
  HTTP:   127.0.0.1:3128
  Use socks5h://127.0.0.1:1080 (DNS resolved through the tunnel)
  Kill switch: n/a (proxy mode)
```

Default listeners (loopback only, configurable under `[proxy]`):

| Proxy | Default address | Config key |
|---|---|---|
| SOCKS5 (no-auth, CONNECT + UDP ASSOCIATE) | `127.0.0.1:1080` | `[proxy] socks5_listen` |
| HTTP (CONNECT + plain HTTP forwarding) | `127.0.0.1:3128` | `[proxy] http_listen` (`""` disables) |

Point an app at it:

```bash
# curl — note socks5h (see the DNS caveat below)
curl --proxy socks5h://127.0.0.1:1080 https://ifconfig.me

# Anything that honours the standard environment variables
export ALL_PROXY=socks5h://127.0.0.1:1080
export HTTP_PROXY=http://127.0.0.1:3128 HTTPS_PROXY=http://127.0.0.1:3128
```

For a browser, set a manual SOCKS5 proxy of `127.0.0.1` port `1080` and enable
"Proxy DNS when using SOCKS v5" (Firefox) or use an extension/launch flag that
does the equivalent.

> [!IMPORTANT]
> Use **`socks5h://`**, not `socks5://`. With `socks5h` the proxy resolves the
> hostname inside the tunnel; with plain `socks5` your app resolves it locally
> and the DNS lookup leaks to your normal resolver.

If the tunnel is down or reconnecting, proxied requests **fail** (SOCKS5
general failure, HTTP `502`). They never fall back to a direct connection.
Switching modes: `--mode` on `connect`, `[connection] mode` in the config, or
the TUI Settings tab. If you omit `--mode`, the config value is used.
More in [docs/usage.md](docs/usage.md).

### macOS full tunnel

> [!NOTE]
> The macOS full tunnel is now the **default** on macOS and has been verified
> working on real hardware (Apple silicon, live Proton account): real exit IP
> through Proton, in-tunnel DNS, the `pf` kill switch, and clean teardown that
> restores the network. It is newly stabilized — if you prefer to protect only
> specific apps, proxy mode is still available via `--mode proxy`.

```bash
pvpnctl connect fastest                 # full tunnel is the default on macOS
pvpnctl connect fastest --mode proxy    # or protect only apps you point at the proxy
```

What it does on macOS:

- Creates a `utun` interface (WireGuard, Stealth/TLS, or `smart` fallback) with
  address `10.2.0.2` peered to `10.2.0.1`, and sends all IPv4 traffic through
  it using split-default routes (`0.0.0.0/1` and `128.0.0.0/1`).
- Blocks IPv6 with reject routes (`::/1` and `8000::/1`) so it cannot leak
  around the IPv4-only tunnel.
- Sets DNS through `scutil`: the tunnel resolver (`10.2.0.1`) becomes the
  default resolver (or your custom DNS if configured).
- Enables a `pf` kill switch (anchor `com.apple/250.pvpn`) that allows only the
  tunnel and what is needed to reach Proton, and drops everything else. The
  kill switch is remembered, and `pvpnd` re-applies it when it starts.
- Re-establishes the connection after network changes and wake from sleep.
- Refuses to connect if another VPN already owns the default route.

Full tunnel is the default on macOS (same as Linux); omit `--mode` to use it,
or pass `--mode proxy` to protect only the apps you point at the local proxy.

**Recovery.** `pvpnctl disconnect` or Ctrl-C on `pvpnd` tears the tunnel down and
restores the network — no reboot needed. If the daemon is already gone (a crash,
or a forced reboot that left the kill-switch marker on disk) and the network is
left blocked, run `sudo ./pvpn-recover-macos.sh` from the checkout to restore it.
See the [usage guide](docs/usage.md#troubleshooting) for details.

> [!CAUTION]
> **Known limitation: boot-window kill-switch gap.** On macOS there is **no**
> kill-switch protection between boot and `pvpnd` starting under launchd. Linux
> does not have this gap, because its systemd pre-boot unit loads the firewall
> rules before the network is up. On a Mac, traffic can leave the machine
> unprotected for the short window before the daemon starts and re-applies the
> kill switch.

### Keybindings

| Key | Action |
|-----|--------|
| `1` | Status tab |
| `2` | Servers tab |
| `3` | Settings tab |
| `4` | Profiles tab (list / connect / edit / delete) |
| `Enter` | Select server / connect |
| `S` | Save the current server selection and filters as a new profile (Servers tab) |
| `d` | Disconnect |
| `/` | Search servers |
| `t` | Toggle Tor filter |
| `s` | Toggle Streaming filter |
| `p` | Toggle P2P filter |
| `c` | Toggle Secure Core filter |
| `Esc` | Back |
| `Ctrl+C` | Close the UI (in the daemon setup the VPN stays connected; standalone it disconnects) |

A persistent, state-aware **footer hotkey bar** at the bottom of every tab
surfaces these hints for the current view, including the `Ctrl+C` behaviour
(daemon mode: "close UI (VPN stays up)"; standalone: "disconnect & quit").

### Profiles

A profile is a saved connection preset: a target, optional server filters, and
optional overrides for mode, protocol and a few features. Profiles work the
same on Linux and macOS and in either connection mode. Define them as
`[[profile]]` blocks in the config file, or manage them from the TUI Profiles
tab (`4`: list, connect, edit, delete) — press `S` on the Servers tab to turn
the current selection and filters into a new profile.

```toml
[connection]
auto_connect = true                # existing setting: connect automatically when the daemon starts
auto_connect_profile = "work"      # optional: use this profile for that auto-connect

[[profile]]
name = "work"
target = "country:CH"
filters = ["secure_core"]
mode = "proxy"
protocol = "stealth"
netshield = 2

[[profile]]
name = "streaming-de"
target = "city:DE/Frankfurt"
filters = ["streaming"]
```

`name` and `target` are required. `target` is one of:

| Target | Meaning |
|---|---|
| `fastest` | the best-scoring server overall |
| `country:CC` | the best server in a country (two-letter code, e.g. `country:CH`) |
| `city:CC/City` | the best server in a city (e.g. `city:DE/Frankfurt`) |
| `server:NAME` | one specific server (e.g. `server:DE#905`) |

The target is resolved to a concrete server at connect time using the same
selection logic as `pvpnctl connect`, honouring `filters` (any of `p2p`,
`secure_core`, `tor`, `streaming`). If the profile needs a server your plan
does not include, the error says so, which is distinguished from "no server
matches".

Optional fields: `mode` (`tunnel` or `proxy`), `protocol` (`smart`,
`wireguard` or `stealth`), `netshield` (`0`, `1` or `2`), `port_forwarding`
and `killswitch` (tunnel mode only; ignored in proxy mode). **Any of these you
leave out inherit your global setting** from Settings / `config.toml` at
connect time. `filters` is not inherited: omitted means no filters.

A malformed profile (unknown key, bad value, duplicate or missing name) is
**skipped with a warning** — it never stops the daemon from starting and never
affects your other profiles. `pvpnctl profiles` lists what loaded and shows
the warnings for anything skipped; it reads the config directly, so it works
even when the daemon is not running. `auto_connect_profile` only takes effect
when `auto_connect = true`; it replaces the default "last country" auto-connect
choice. If it names a profile that did not load or cannot be resolved, the
daemon logs the error and does not auto-connect (it does not fall back).

### Live stats

While connected, the daemon tracks live stats and reports them in both tunnel
and proxy mode, on Linux and macOS:

- **Rx / Tx rate** (`rx_rate`, `tx_rate`) — bytes per second, averaged over
  the last few transfer samples
- **Latency** (`latency_ms`) — round-trip time of a DNS probe to the tunnel's
  resolver
- **VPN IP** (`vpn_ip`) — the IP Proton observes for your tunneled/proxied
  traffic, probed live via Proton's own `/vpn/v1/location` endpoint (no
  third-party service) — what a browser on the VPN actually egresses as
- **Your IP** (`your_ip`) — your real public IP. Probed live in proxy mode
  (host traffic is direct); in tunnel mode the kill switch blocks the direct
  path once connected, so it is a snapshot taken just before connecting and
  flagged `your_ip_pre_connect`
- **Proxied connections** (`proxy_active`) — number of open proxied
  connections (proxy mode only)

The live **VPN IP** / **Your IP** rows replace the earlier *listed* exit IP. The
older `exit_ip` field (the server's advertised IP from the server list) is still
present in `--json` for back-compat but is no longer shown in the TUI, because
the listed IP can differ from the IP traffic actually egresses as. While the
first probe is in flight the TUI shows `checking…` (`ip_probing`), retrying
quickly until a reading lands; a probe that then fails keeps the last good value,
re-probing every 60 seconds, and the rows re-check automatically after a
reconnect. The rows appear only against a daemon that reports them, so an older
daemon or a standalone `pvpn` leaves the view unchanged.

On the TUI Status tab they drive a live dashboard — a throughput graph
(↓ download / ↑ upload) with current-rate labels, a daemon-only latency
sparkline, and side-by-side Connection and Live panels — and they are also in
`pvpnctl status --json`, which prints the full daemon status as JSON (the stats
above plus state, server, mode, byte counters, proxy addresses and so on).
Fields with no value yet, such as a rate before the first samples, are omitted.

```bash
pvpnctl status --json | jq '{rx_rate, tx_rate, latency_ms, vpn_ip, your_ip}'
```

### Port forwarding

Enable **Port Forwarding** (Settings tab, or `[features] port_forwarding = true`)
on a paid plan to get an inbound port from Proton via NAT-PMP. It now works in
**both** tunnel and proxy mode:

- **Tunnel mode** — inbound traffic reaches the host directly on the forwarded
  port, as before. No relay is involved.
- **Proxy mode** — pVPN obtains the port *through the tunnel* and **relays
  inbound traffic to your local app on `127.0.0.1:<port>`**. Point your app
  (e.g. a BitTorrent client) at that port, listening on localhost, exactly as in
  tunnel mode.

Either way, use the port shown by `pvpnctl status` / the TUI Status tab:

```console
$ pvpnctl status
...
Port fwd: 51820 (TCP+UDP) — relaying to 127.0.0.1:51820
```

The hint after the port tells you whether a local app is bound to it:
`— relaying to 127.0.0.1:<port>` means pVPN is delivering inbound traffic to it;
`— nothing listening on 127.0.0.1:<port>` means no local app is bound to that
port yet, so start/point your app at it.

> [!IMPORTANT]
> **qBittorrent / BitTorrent clients in proxy mode.** Because the relay delivers
> inbound peers from the host loopback, your client sees **every inbound peer as
> `127.0.0.1`**. Turn on **"Allow multiple connections from the same IP address"**
> (qBittorrent: Options → Advanced), or peers get collapsed into a single
> connection.

Limitations: IPv4 only; the relay applies to **proxy mode** only (in tunnel mode
inbound reaches the host directly, so no relay is needed); and the Proton-assigned
port can change on reconnect — the relay retargets to the new port automatically.

### Settings

Toggle features from the settings tab -- changes apply on next connection:

- **Connection mode** -- Tunnel (system-wide; the default on Linux and macOS) or Proxy (local SOCKS5/HTTP)
- **Kill Switch** -- block all traffic if VPN drops (tunnel mode only, Linux and macOS; n/a in proxy mode)
- **VPN Accelerator** -- split TCP for faster throughput
- **Moderate NAT** -- deterministic NAT (useful for gaming/P2P)
- **Port Forwarding** -- get an inbound port (NAT-PMP), displayed in the status tab; works in tunnel and proxy mode (in proxy mode it is relayed to `127.0.0.1:<port>` — see [Port forwarding](#port-forwarding))
- **NetShield** -- block malware, ads, and trackers at DNS level
- **Language** -- English, German (Deutsch) or French (Français). By default the TUI follows your system locale (`LANG`, `LC_MESSAGES`, ...); pick a language here to override it. Want pVPN in your language? See [internal/i18n/locales](internal/i18n/locales/README.md): it's one file to translate.

Custom DNS can be set from the Settings tab in the TUI (select the **DNS** row, press Enter, type your servers), or edited directly in `/etc/pvpn/config.toml` (`/Library/Application Support/pvpn/config.toml` on macOS):

```toml
[dns]
custom_dns = ["1.1.1.1", "8.8.8.8"]
```

Note: Custom DNS bypasses NetShield ad/tracker blocking. In proxy mode custom DNS servers are queried through the tunnel (IPv4 servers only).

## How it works

`pvpnd` runs as a system service (systemd on Linux, launchd on macOS) and owns the VPN connection. `pvpn` (TUI) and `pvpnctl` (CLI) are unprivileged clients that talk to it over a Unix socket IPC (`/run/pvpn/pvpn.sock` on Linux, `/var/run/pvpn/pvpn.sock` on macOS).

**Tunnel mode (Linux)** — the daemon owns the WireGuard interface, routes, DNS, kill switch, certificate rotation and reconnection:

1. Authenticates via Proton's SRP protocol
2. Fetches server list and certificates
3. Creates a WireGuard interface (`pvpn0`) via netlink
4. Sets up fwmark-based policy routing (all traffic through tunnel)
5. Connects Local Agent via mTLS to negotiate features
6. Switches DNS to Proton's resolver (or custom DNS if configured)
7. On disconnect: tears everything down in reverse order

**Tunnel mode (macOS)** — the daemon creates a `utun` interface, installs split-default IPv4 routes plus IPv6 reject routes, sets DNS through `scutil`, and loads a `pf` kill switch in anchor `com.apple/250.pvpn`. It also watches for network changes (PF_ROUTE) and sleep/wake. Verified working on real hardware; see [macOS full tunnel](#macos-full-tunnel).

**Proxy mode (Linux and macOS)** — the daemon runs WireGuard in userspace on a gVisor network stack (no OS network interface), and the SOCKS5/HTTP listeners dial out through that stack. The host's routes, DNS and firewall are never touched.

For the full picture (IPC, the proxy internals, the per-OS platform layer and the security model) see [docs/architecture.md](docs/architecture.md); for task-oriented how-tos see [docs/usage.md](docs/usage.md).

## Config

| | Linux | macOS |
|---|---|---|
| Config | `/etc/pvpn/config.toml` | `/Library/Application Support/pvpn/config.toml` |
| Session (`session.enc`, encrypted with a machine-id derived key) | `/var/lib/pvpn/session.enc` | `/Library/Application Support/pvpn/session.enc` |
| IPC socket | `/run/pvpn/pvpn.sock` | `/var/run/pvpn/pvpn.sock` |

Both are owned `root:pvpn` and group-writable so members of the `pvpn` group
(the TUI/CLI user) can read and change them. Relevant keys:

```toml
[connection]
mode = "tunnel"            # "tunnel" (default on Linux and macOS) or "proxy"

[proxy]
socks5_listen = "127.0.0.1:1080"
http_listen   = "127.0.0.1:3128"   # "" disables the HTTP proxy
```

Proxy listen addresses must be loopback. See
[docs/usage.md](docs/usage.md#the-config-file) for every key.

## License

GPL-3.0 -- required by ProtonVPN/go-vpn-lib dependency.
