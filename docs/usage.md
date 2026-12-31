# pVPN usage guide

Task-oriented instructions for installing, connecting and troubleshooting pVPN.
For how it works internally, see [architecture.md](architecture.md).

> **Read this first: what runs where.**
> - **Linux:** a system-wide VPN (**tunnel mode**, the default) *and* **proxy mode**.
> - **macOS:** the system-wide **tunnel mode** is the default and is verified
>   working on real hardware (see [macOS tunnel mode](#macos-tunnel-mode)).
>   **Proxy mode** is also available (`--mode proxy`): only apps you point at the
>   local SOCKS5/HTTP proxy are protected; everything else keeps using your
>   normal connection. macOS **defaults to `mode = "tunnel"`** (same as Linux),
>   so you do not need to pass `--mode` (see [Settings](#settings)).

Contents: [Install](#install) · [Where things live](#where-things-live) ·
[Launching the TUI](#launching-the-tui) ·
[First-time login](#first-time-login) · [Connecting](#connecting) ·
[Pointing apps at the proxy](#pointing-apps-at-the-proxy) ·
[Port forwarding](#port-forwarding) ·
[Checking status](#checking-status) · [Settings](#settings) ·
[The config file](#the-config-file) · [Troubleshooting](#troubleshooting) ·
[Uninstall](#uninstall)

## Install

### Linux

```bash
curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/install.sh | sudo bash
```

Installs `pvpn`, `pvpnd` and `pvpnctl` to `/usr/local/bin`, the `pvpnd` systemd
unit (enabled and started), the pre-boot kill-switch unit, creates the `pvpn`
group and adds you to it. Open a new shell (or `newgrp pvpn`) so the group
applies. Pin a release with `PVPN_VERSION=v0.2.0 ... | sudo -E bash`. AUR, Nix
and build-from-source routes are in the [README](../README.md#install).

Requirements: `systemd`, Linux 5.6+ for tunnel mode, `nft` if you use the kill
switch.

### macOS

```bash
curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/install.sh | sudo bash
```

The same script detects macOS. It downloads the `darwin-arm64` or `darwin-amd64`
binaries, verifies `SHA256SUMS` if the release publishes it, installs them to
`/usr/local/bin`, installs `/Library/LaunchDaemons/com.pvpn.pvpnd.plist` and
loads it with `launchctl`. This requires a release that publishes
`pvpn-darwin-*`, `pvpnd-darwin-*` and `pvpnctl-darwin-*` assets; if the release
has none, build from source (below). `curl`, `shasum` and `launchctl` must be
present (they are on stock macOS).

#### macOS: build from source

```bash
git clone https://github.com/YourDoritos/pVPN.git && cd pVPN
make build                      # builds pvpnd, pvpn, pvpnctl for this machine
sudo mkdir -p /usr/local/bin
sudo install -m755 pvpn pvpnd pvpnctl /usr/local/bin/
sudo install -d -m755 -o root -g wheel "/Library/Application Support/pvpn" /Library/Logs/pvpn
sudo install -m644 -o root -g wheel dist/com.pvpn.pvpnd.plist /Library/LaunchDaemons/
sudo launchctl bootstrap system /Library/LaunchDaemons/com.pvpn.pvpnd.plist
```

`make install` is Linux/systemd-only, so on macOS use the steps above. They
mirror what `install.sh` does; the macOS installer has not yet been exercised
on a real device in CI, so report anything that differs.

## Where things live

Paths come from `internal/config` (`paths_linux.go`, `paths_darwin.go`) and the
installers.

| What | Linux | macOS |
|---|---|---|
| Binaries | `/usr/local/bin/{pvpn,pvpnd,pvpnctl}` | `/usr/local/bin/{pvpn,pvpnd,pvpnctl}` |
| Config | `/etc/pvpn/config.toml` | `/Library/Application Support/pvpn/config.toml` |
| Session (encrypted), server cache | `/var/lib/pvpn/session.enc`, `servers.json` | `/Library/Application Support/pvpn/session.enc`, `servers.json` |
| IPC socket | `/run/pvpn/pvpn.sock` | `/var/run/pvpn/pvpn.sock` |
| Service definition | `/etc/systemd/system/pvpnd.service` (+ `pvpn-preboot-killswitch.service`) | `/Library/LaunchDaemons/com.pvpn.pvpnd.plist` |
| Daemon logs | `journalctl -u pvpnd` | `/Library/Logs/pvpn/pvpnd.log` |
| Group | `pvpn` (created by the installer) | `admin` (built in, no setup) |

The config and data directories are `root:pvpn` (macOS: `root:admin`) mode
`0750`; `config.toml` and `session.enc` are `0660` in the same group, so members
of that group can use and edit them. The socket is `0660` in that group
(root-only if the group is missing). On macOS the group is `admin`, which every
administrator account is already in.

## Launching the TUI

Run `pvpn` as your normal user — **no `sudo`**:

```bash
pvpn
```

That opens the terminal UI. It talks to the `pvpnd` daemon over a Unix socket,
so the daemon has to be running first:

- **Installed via the installer** (systemd on Linux, launchd on macOS): `pvpnd`
  starts automatically at boot — there is nothing to do, just run `pvpn`.
- **Running from source or by hand:** start the daemon first with `sudo pvpnd`
  (it needs root), then run `pvpn` in another shell.

To reach the socket you must be in the `pvpn` group on Linux, or an admin user
on macOS (the installer sets this up). If `pvpn` cannot reach the daemon it says
so on startup — see [Troubleshooting](#troubleshooting).

Press **`Ctrl+C`** to close the TUI. In the normal daemon setup this only exits
the UI — **the VPN stays connected** in the background; reopen `pvpn` any time.
Everything the TUI does is also scriptable with `pvpnctl` (see
[Connecting](#connecting)). Run `pvpn --help` for its few flags.

### The Status dashboard

While connected, the Status tab is a live dashboard rather than a static card:

- A **header strip** — the connection badge, the server and country (with
  flag), the entry→exit route when you are on Secure Core, and the connection
  duration.
- A **throughput graph** — a dual-series braille line of download (`↓`) and
  upload (`↑`) rate, with the current rates labelled above it and a compact
  rate scale down the side. It reads **"Waiting for traffic…"** until the first
  samples arrive, and is drawn in both tunnel/daemon and standalone mode.
- A **latency sparkline** beside the latency row — **daemon mode only**; a
  standalone `pvpn` has no latency source, so the row and sparkline are omitted.
- **Connection** and **Live** info panels side by side: server IP, protocol and
  mode (or, in proxy mode, the SOCKS5/HTTP listener addresses and the
  kill-switch-n/a note), the live VPN IP and your real IP, byte totals, the
  forwarded port, and the proxied-connection count.

On a narrow or short terminal the dashboard falls back to the earlier
single-column compact card.

A **footer hotkey bar** is pinned to the bottom of every tab and is
state-aware. It always shows the quit hint — in the normal daemon setup
**`Ctrl+C close UI (VPN stays up)`**, so closing the TUI leaves the VPN
connected in the background (reopen `pvpn` any time); running `pvpn`
standalone instead shows **`Ctrl+C disconnect & quit`** plus a note to run
`pvpnd` for a background VPN. After the quit hint come the context keys for the
current view (`d disconnect` / `d back`, `r refresh`). The per-view key hints
now live here, in the footer, rather than in each card.

## First-time login

Easiest: open the TUI with `pvpn` (see [Launching the TUI](#launching-the-tui)) —
the first screen is a login screen; enter your Proton
credentials (and a 2FA code if enabled). The session is saved encrypted and
survives restarts.

From the CLI:

```bash
pvpnctl login <username> <password>
pvpnctl login <username> <password> <2fa-code>   # if 2FA is on
```

If 2FA is required and you omitted the code, `pvpnctl` says so and exits;
re-run with the code. Passing a password on the command line exposes it to shell
history and process listings, so prefer the TUI on shared machines.

## Connecting

`pvpnctl connect [server] [--protocol P] [--mode M]`

- `server`: a server name (`DE#905`), a country code (`DE`) or `fastest` (the
  default if omitted).
- `--protocol`: `smart` (default via config), `wireguard` or `stealth`.
- `--mode`: `tunnel` or `proxy`. If omitted, the daemon uses `[connection] mode`
  from the config (default `tunnel` on both Linux and macOS). Any other value
  is rejected before contacting the daemon: `invalid --mode "x" (want tunnel or proxy)`.

`connect` returns immediately with "Connection initiated"; the connection comes
up in the background. Check it with `pvpnctl status`.

### Tunnel mode (Linux)

System-wide: every app is routed through the VPN, DNS is switched to Proton's,
and (by default) the nftables kill switch blocks non-VPN traffic.

```bash
pvpnctl connect fastest              # same as: pvpnctl connect fastest --mode tunnel
pvpnctl connect DE --protocol stealth
pvpnctl status
pvpnctl disconnect
```

On macOS the full tunnel is the default and works the same way; see
[macOS tunnel mode](#macos-tunnel-mode) below.

### macOS tunnel mode

> **Verified on real hardware** (Apple silicon, live Proton account): traffic
> exits through Proton, DNS is captured in-tunnel, the `pf` kill switch holds,
> and disconnect restores the network. It is the macOS default. If networking
> ever misbehaves, Ctrl-C on `pvpnd` or `pvpnctl disconnect` always restores it
> (see recovery below) — no reboot needed.

```bash
pvpnctl connect fastest --mode tunnel     # explicit, per connect
pvpnctl connect DE --mode tunnel --protocol stealth
pvpnctl status
pvpnctl disconnect
```

You can also pick **Connection mode: Tunnel** in the TUI Settings tab, or set
`[connection] mode = "tunnel"` in the config. The full tunnel is the macOS
default, so a fresh config connects in tunnel mode without `--mode`; pass
`--mode proxy` (or set `[connection] mode = "proxy"`) to use the per-app proxy
instead.

Access: as with the rest of the daemon on macOS, your account must be an
administrator (member of the `admin` group) to reach `pvpnd`. The daemon itself
runs as root and does the privileged work (utun, routes, DNS, `pf`); the client
needs no `sudo`.

What it does:

- Creates a `utunN` interface (`10.2.0.2` peered to `10.2.0.1`) running
  WireGuard, Stealth (WireGuard-over-TLS) or the `smart` fallback between them.
- Routes all IPv4 through the tunnel with split-default routes (`0.0.0.0/1` and
  `128.0.0.0/1`), and blocks IPv6 with reject routes (`::/1` and `8000::/1`) so
  it cannot leak.
- Sets DNS through `scutil`; the tunnel resolver `10.2.0.1` becomes the default
  resolver (or your custom DNS if set).
- Loads a `pf` kill switch in anchor `com.apple/250.pvpn` (an allow-list followed
  by `block drop out quick all`, with no exemption for established
  connections). The kill switch setting is persisted and `pvpnd` re-applies it
  when it starts.
- Reconnects on network changes and after sleep/wake.
- **Refuses to connect if another VPN already owns the default route**; turn the
  other VPN off first.

**Known limitation: boot-window kill-switch gap.** On macOS there is **no**
kill-switch protection between boot and `pvpnd` starting under launchd. Linux
does not have this gap: its systemd pre-boot unit loads the firewall rules before
the network is up. On a Mac, traffic can leave unprotected for the short window
before the daemon starts and re-applies the kill switch.

### Proxy mode (Linux and macOS)

The daemon runs WireGuard in userspace and exposes it as local proxies. Nothing
on the host changes: no routes, no system DNS, no firewall rules, no kill switch.

```bash
pvpnctl connect fastest --mode proxy
pvpnctl connect NL --mode proxy --protocol stealth
pvpnctl status
pvpnctl disconnect
```

Default listeners (both loopback-only; change them under `[proxy]`):

| Proxy | Address | Config key |
|---|---|---|
| SOCKS5 | `127.0.0.1:1080` | `[proxy] socks5_listen` |
| HTTP | `127.0.0.1:3128` | `[proxy] http_listen` (`""` disables it) |

Proxy mode needs no extra privileges beyond the daemon, which already runs as
root. In `smart` protocol mode the daemon tries WireGuard for 5 seconds and falls
back to Stealth; "connected" means a WireGuard handshake completed *and* a DNS
lookup through the tunnel succeeded.

**Switching to proxy mode on Linux removes an active kill switch.** When a proxy
connection starts, `pvpnd` deletes the `pvpn_killswitch` nftables table and the
pre-boot kill-switch state, because those rules would block all host traffic
that is not going through the proxy. Apps not pointed at the proxy then connect
directly. Only one connection exists at a time, and a new `connect` replaces the
previous one.

## Pointing apps at the proxy

Use **`socks5h://`**, not `socks5://`. With `socks5h` the app sends the hostname
to the proxy, which resolves it inside the tunnel (so Proton's resolver and
NetShield apply and nothing leaks). With plain `socks5` the app resolves the name
itself on your normal network and only then connects through the proxy, leaking
the lookup. The SOCKS5 proxy supports no-auth `CONNECT` and `UDP ASSOCIATE` for
IPv4 and domain-name targets; it refuses IPv6 literals and `BIND`.

Check that it works and compare exit IPs:

```bash
curl https://ifconfig.me                                       # your real IP
curl --proxy socks5h://127.0.0.1:1080 https://ifconfig.me      # the VPN exit IP
curl --proxy http://127.0.0.1:3128    https://ifconfig.me      # HTTP proxy, same exit
```

### Shell and CLI tools

```bash
export ALL_PROXY=socks5h://127.0.0.1:1080       # curl, many CLIs
# or, for tools that only read the HTTP variables:
export HTTP_PROXY=http://127.0.0.1:3128
export HTTPS_PROXY=http://127.0.0.1:3128
export NO_PROXY=localhost,127.0.0.1             # keep local traffic direct
```

`ALL_PROXY` support varies by tool; `curl` honours it, while others only read
`HTTP_PROXY`/`HTTPS_PROXY`. `unset ALL_PROXY HTTP_PROXY HTTPS_PROXY` to stop
using the proxy.

### git

```bash
git config --global http.proxy socks5h://127.0.0.1:1080   # HTTPS remotes
# SSH remotes, via netcat (macOS ships OpenBSD nc):
GIT_SSH_COMMAND="ssh -o ProxyCommand='nc -X 5 -x 127.0.0.1:1080 %h %p'" git clone git@host:org/repo.git
```

Undo the first with `git config --global --unset http.proxy`.

### Browsers

- **Firefox:** Settings > General > Network Settings > Settings > Manual proxy
  configuration. SOCKS Host `127.0.0.1`, Port `1080`, SOCKS v5, and tick **Proxy
  DNS when using SOCKS v5** (this is the `socks5h` behaviour).
- **Chrome/Chromium:** launch with a SOCKS proxy flag. Chromium resolves names
  through a SOCKS5 proxy itself:
  ```bash
  google-chrome --proxy-server="socks5://127.0.0.1:1080"                  # Linux
  open -na "Google Chrome" --args --proxy-server="socks5://127.0.0.1:1080" # macOS
  ```
  Using a dedicated profile (`--user-data-dir=...`) keeps proxied and normal
  browsing separate.
- **macOS system proxy (optional):** apps that follow the system settings can be
  pointed at it with `networksetup`; this is a macOS setting, not something pVPN
  manages, and it stops working (requests fail) whenever the tunnel is down:
  ```bash
  networksetup -setsocksfirewallproxy Wi-Fi 127.0.0.1 1080
  networksetup -setsocksfirewallproxystate Wi-Fi off     # turn it off again
  ```

### What happens when the tunnel is down

While the VPN is connecting, reconnecting or disconnected, proxied requests
**fail closed**: SOCKS5 clients get a general-failure reply and the HTTP proxy
returns `502 Bad Gateway`. They never fall back to your direct connection. The
listeners stay open during reconnects, so apps recover on their own once the
tunnel is back. Apps *not* configured to use the proxy are unaffected, and not
protected either: proxy mode has no kill switch.

## Port forwarding

Enable **Port Forwarding** in the TUI Settings tab, or set
`[features] port_forwarding = true` (a paid Proton plan with NAT-PMP is
required), then connect to a server that supports it (P2P servers). pVPN gets an
inbound port from Proton and renews it automatically. This works in **both**
tunnel and proxy mode:

- **Tunnel mode** — inbound traffic reaches the host directly on the forwarded
  port, as before. No relay is involved.
- **Proxy mode** — pVPN obtains the port *through the tunnel* (NAT-PMP driven
  via the netstack) and **relays inbound traffic to your local app on
  `127.0.0.1:<port>`** — TCP per connection and UDP per peer. Point your app at
  that port, listening on localhost, exactly as you would in tunnel mode.

Find the port with `pvpnctl status` (or the TUI Status tab):

```console
$ pvpnctl status
...
Port fwd: 51820 (TCP+UDP) — relaying to 127.0.0.1:51820
```

The hint after the port reflects your local side:

- `— relaying to 127.0.0.1:<port>` — a local app is bound to the port and pVPN
  is delivering inbound traffic to it.
- `— nothing listening on 127.0.0.1:<port>` — no local app is bound yet; start
  your app and point it at that port.

> **qBittorrent / BitTorrent clients (proxy mode).** The relay delivers inbound
> peers from the host loopback, so your client sees **every inbound peer as
> `127.0.0.1`**. Enable **"Allow multiple connections from the same IP address"**
> (qBittorrent: Options → Advanced), or peers get collapsed into one connection.

Limitations: IPv4 only; the relay is specific to **proxy mode** (in tunnel mode
inbound reaches the host directly, so there is nothing to relay); and the
Proton-assigned port can change on reconnect — the relay retargets to the new
port automatically, so re-check `pvpnctl status` after a reconnect.

## Checking status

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

- `Mode` is `tunnel` or `proxy` (older daemons that do not report a mode show
  `tunnel`).
- The `Proxy:` block appears only when connected in proxy mode. The addresses
  are the ones the daemon actually bound, which is what you configure apps with.
  The `HTTP:` line is omitted when the HTTP proxy is disabled.
- Other states print `Status: Connecting...` / `Reconnecting...`, `Status: Not
  logged in` (run `pvpnctl login`), or the raw state name.
- `pvpnctl status --format waybar` prints JSON for status bars. The TUI Status
  tab shows the same information, including the proxy section and the
  `socks5h://` hint.

Other commands: `pvpnctl servers [CC]` lists online servers (optionally for one
country code), `pvpnctl disconnect`, `pvpnctl version`, `pvpnctl help`.

## Settings

Change settings in the TUI Settings tab (`pvpn`, press `3`); they are written to
`config.toml` and **apply on the next connect** (the kill switch toggle also
applies to a live tunnel-mode connection).

- **Connection mode** (`[connection] mode`): Tunnel or Proxy. This is the default
  used when you connect from the TUI or run `pvpnctl connect` without `--mode`,
  and by auto-connect. The default is Tunnel on both Linux and macOS.
- **Kill Switch** (`[connection] killswitch`, default on): tunnel mode only
  (nftables on Linux, `pf` on macOS). In
  proxy mode it is **n/a**: there is no host kill switch, and the toggle has no
  effect on a proxy connection.
- **VPN Accelerator**, **Moderate NAT**, **NetShield**: requested through the
  connection certificate in both modes. **Port Forwarding** (NAT-PMP) also works
  in both modes; in proxy mode the forwarded port is relayed to your local app
  on `127.0.0.1:<port>` (see [Port forwarding](#port-forwarding)).
- **DNS** (`[dns] custom_dns`): custom resolvers. In proxy mode they are queried
  through the tunnel (IPv4 servers only). Custom DNS bypasses NetShield.
- **Language**: follows the system locale unless overridden.

To set the mode without the TUI, add it to the config file (see below). Members
of `pvpn` can edit the file directly; if you create it with `sudo`, `pvpnd`
resets its ownership to `root:pvpn` `0660` the next time it starts.

## The config file

TOML at `/etc/pvpn/config.toml` (Linux) or
`/Library/Application Support/pvpn/config.toml` (macOS). Missing keys use the
defaults below; the daemon and TUI rewrite the file when settings change.

```toml
[connection]
mode         = "tunnel"    # "tunnel" or "proxy" (default "tunnel" on Linux and macOS)
protocol     = "smart"     # "smart", "wireguard" or "stealth"
default_port = 51820
killswitch   = true        # tunnel mode only
auto_connect = false
reconnect    = true

[proxy]                    # used in proxy mode
socks5_listen = "127.0.0.1:1080"   # required in proxy mode
http_listen   = "127.0.0.1:3128"   # "" disables the HTTP proxy

[features]
netshield       = 0        # 0 off, 1 malware, 2 malware+ads+trackers
vpn_accelerator = true
moderate_nat    = false
port_forwarding = false

[dns]
custom_dns = []            # e.g. ["1.1.1.1", "8.8.8.8"]

[ui]
language = "auto"
```

(The file also stores `[server]` state such as `last_server`, `history` and the
filter toggles.)

Rules for `[proxy]`:

- Both addresses must be **loopback** (`127.0.0.1`, `::1`, or a name that
  resolves only to loopback). Anything else fails the connect with
  `proxy.socks5_listen must be a loopback address`. The proxy has no
  authentication and is never meant to be reachable from the network.
- `socks5_listen` cannot be empty in proxy mode.
- Change a port to avoid a clash, e.g. `socks5_listen = "127.0.0.1:9050"`, then
  reconnect.

## Troubleshooting

**`Cannot connect to pvpnd` / the TUI cannot find the daemon.** The daemon is not
running or you cannot reach its socket.
- Linux: `systemctl status pvpnd`, `journalctl -u pvpnd -e`.
- macOS: `sudo launchctl print system/com.pvpn.pvpnd` and
  `tail -n 50 /Library/Logs/pvpn/pvpnd.log`.
- Permission denied on the socket or `config.toml`: on Linux you are not in the
  `pvpn` group yet, or the shell has not picked it up (open a new shell). On
  macOS your account must be an administrator (member of `admin`); a standard
  user cannot reach the daemon.

**`<addr> is already in use (proxy.socks5_listen)`** (or `proxy.http_listen`).
Another process holds the port. Find it with `lsof -nP -iTCP:1080 -sTCP:LISTEN`,
stop it, or change the named config key and reconnect. The error appears in the
daemon log and as a `state-changed` error event (the TUI shows it); `pvpnctl
connect` itself only reports "Connection initiated", so check `pvpnctl status`
and the log if nothing connects.

**`... must be a loopback address`.** A `[proxy]` address is not
`127.0.0.1`/`::1`/`localhost`. Fix the key named in the error.

**Proxy is up but requests fail (SOCKS5 "general failure", HTTP 502).** The
tunnel is down, connecting or reconnecting; the proxy deliberately refuses rather
than going direct. Run `pvpnctl status`: if it says `Reconnecting`, wait for it
to finish. Persistent failures usually mean the server or protocol is blocked;
try `--protocol stealth` or another server. Also confirm your app really uses
`socks5h://127.0.0.1:1080` and not a different port. On macOS, recovery after
sleep or a network change relies on the daemon's network-change and wake
monitors; if a connection does not come back after a few minutes, check
`/Library/Logs/pvpn/pvpnd.log` and reconnect with `pvpnctl connect`.

**Traffic is not going through the VPN at all (macOS, proxy mode).** Proxy mode
is per-app: anything not configured to use `127.0.0.1:1080` / `:3128` uses your
normal connection. The default on macOS is the full tunnel (`--mode tunnel`),
which protects everything; see [macOS tunnel mode](#macos-tunnel-mode).

**macOS: `pvpnctl connect` does not connect in tunnel mode.** Check
`pvpnctl status` and `/Library/Logs/pvpn/pvpnd.log` (or run `pvpnd --log-file
<path>`). It refuses to start if another VPN already owns the default route
(disconnect the other VPN first). To recover connectivity at any time, Ctrl-C
`pvpnd` or run `pvpnctl disconnect`. To use the per-app proxy instead, pass
`--mode proxy` or set `[connection] mode = "proxy"`.

**macOS: network is blocked after a tunnel-mode crash or stop.** The `pf` kill
switch intentionally blocks all non-VPN traffic, and it is persisted so `pvpnd`
re-applies it at startup (fail closed). A normal `pvpnctl disconnect`, or Ctrl-C
on `pvpnd`, removes it. If the daemon is already gone — it crashed, or a forced
reboot left the on-disk kill-switch marker behind — run the recovery script,
which unconditionally restores networking (flush the `pf` anchor, remove the
marker so the next start does not re-block, delete the leftover routes, restore
DNS):

```bash
sudo ./pvpn-recover-macos.sh        # from your pVPN checkout
```

It is safe and idempotent — run it any time the network is wedged by pVPN. To
clear only the `pf` rules by hand instead, run `sudo pfctl -a com.apple/250.pvpn
-F all` — but that leaves the marker, so the next `pvpnd` start re-blocks.

**DNS lookups leak (visible to your ISP resolver).** The client resolved the name
locally. Use `socks5h://` (or enable "Proxy DNS when using SOCKS v5" in Firefox),
or use the HTTP proxy, which receives the hostname.

**Kill switch did not engage in proxy mode.** By design: proxy mode has no kill
switch (`Kill switch: n/a`). Switching from tunnel to proxy mode on Linux also
removes any active kill switch, see [Proxy mode](#proxy-mode-linux-and-macos).

**Connect fails with `network not available: no default route after 90s`.** The
daemon waits for a default route before contacting Proton; connect Wi-Fi or
Ethernet and retry.

**`invalid --mode "..." (want tunnel or proxy)`.** `--mode` accepts only `tunnel`
or `proxy`.

## Uninstall

One command for both OSes (the script detects the OS). Config and session data
are kept unless you pass `--purge`:

```bash
# keep config and session
curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/uninstall.sh | sudo bash
# also remove config, session data and logs
curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/uninstall.sh | sudo bash -s -- --purge
```

- **Linux:** stops and removes `pvpnd` and the pre-boot kill-switch unit, deletes
  the binaries and the systemd drop-in, and removes the `pvpn` group if it has no
  members. `--purge` also deletes `/var/lib/pvpn` (session, kill-switch state),
  `/etc/pvpn` (config), any legacy per-user `~/.config/pvpn` and
  `~/.local/share/pvpn`, and the live `pvpn_killswitch` table. Installed from
  the AUR? Use `sudo pacman -Rns pvpn-go` instead; from source, `sudo make uninstall`.
- **macOS:** boots out and removes `/Library/LaunchDaemons/com.pvpn.pvpnd.plist`
  and the three binaries. `--purge` also removes
  `/Library/Application Support/pvpn` (config and session), `/Library/Logs/pvpn`
  and `/var/run/pvpn`.
