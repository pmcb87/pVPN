# Proxy mode from the TUI — manual test checklist

On-device verification that **proxy mode can be initiated and run from the TUI**
(the fix in PR #12, where `connectDaemon` now sends the selected mode/protocol
instead of empty strings). These checks need a real terminal, a running daemon,
and a live Proton connection, so CI can't cover them.

> **Verified working 2026-12-24** on macOS (Darwin 25.6.0). Connected in proxy
> from the TUI (US-CA#240); SOCKS5 `127.0.0.1:1080` and HTTP `127.0.0.1:3128`
> both egressed through Proton (`146.70.174.231`), while a no-proxy request used
> the real ISP connection — per-app isolation confirmed.

## How proxy mode works (so the expected results make sense)

- **Proxy mode is daemon-only.** It runs a userspace SOCKS5 + HTTP proxy over an
  in-process WireGuard netstack. Only apps you point at the proxy are tunneled;
  the rest of the system (and IPv6) is untouched. There is no kill switch in
  proxy mode (`n/a`). Tunnel mode, by contrast, routes the whole system.
- **The TUI's selection wins.** The TUI sends the mode on connect; the daemon
  resolves `request mode, else its config mode` (`resolveMode`,
  `internal/daemon/daemon.go`). So a proxy connect from the TUI works even if the
  on-disk config still says `tunnel`.
- **The Status panel is authoritative.** `Mode` there (and in `pvpnctl status`)
  is the *live* connection's mode. The Settings "Connection mode" row is only the
  *pending* choice for the next connect — changing it while connected does **not**
  switch the live session (see Test E1).
- **Save (`s`) matters for persistence, not for the immediate connect.** The
  connect mode comes from the TUI request; but the proxy *listen addresses* and
  *auto-connect* mode are read from the on-disk config, so save if you want proxy
  to survive a daemon restart.

---

## Setup

Use three terminal tabs: **T1 = daemon (foreground)**, **T2 = TUI**,
**T3 = checks**. All commands run from the repo root.

```bash
cd /Users/patrickmcbreen/Projects/protonvpn-cli
make build            # builds ./pvpn ./pvpnd ./pvpnctl in the repo root
```

**T1 — start a clean daemon in the foreground** (so you can watch its log):

```bash
sudo pkill -f pvpnd                 # stop any stale daemon first
sudo ./pvpnd                        # leave this running in its own terminal
```

> Do **not** background it with `sudo ./pvpnd &` — a backgrounded sudo process
> that needs the TTY for the password prompt gets SIGTTIN and suspends.

**Login:** log in only through the TUI login screen. Never type your Proton
password on the CLI. If `./pvpnctl status` (T3) says `Not logged in`, launch the
TUI and log in there first.

Run the **new** binaries with the `./` prefix so you're testing this build, not
any `/usr/local/bin` copy.

---

## Test 1 — Happy path: switch to proxy and connect from the TUI

1. **(T2)** Launch the TUI: `./pvpn`. It should land on the Servers tab (daemon
   mode). If it shows a login screen, log in here.
2. Press `3` for **Settings**. Move to **Connection mode** and press
   `→`/`Enter` until it reads **Proxy**.
3. Press `s` to save — expect the green `Settings saved!` line. (This persists
   `mode = "proxy"` to disk; needed for Tests 8–9.)
4. Press `2` for **Servers**, pick a server, and connect.
5. **(T2)** The view switches to Status. In the **Connection** panel expect:
   - `Mode        Proxy`
   - `SOCKS5      127.0.0.1:1080`
   - `HTTP        127.0.0.1:3128`
   - `Kill switch n/a (proxy mode)`
6. **(T3)** Confirm the daemon agrees:
   ```bash
   ./pvpnctl status          # Mode: proxy + a Proxy: block
   ./pvpnctl status --json   # "mode":"proxy", proxy_socks5/http, vpn_ip/your_ip
   ```
7. **(T3)** Verify traffic really egresses through Proton via the proxy, and that
   non-proxied traffic is **not** affected:
   ```bash
   # via SOCKS5 (DNS through the tunnel):
   curl --socks5-hostname 127.0.0.1:1080 -s https://ifconfig.me ; echo
   # via HTTP proxy:
   curl -x http://127.0.0.1:3128 -s https://ifconfig.me ; echo
   # no proxy — should still show your REAL ISP IP:
   curl -s https://ifconfig.me ; echo
   ```
   **Expect:** the first two return the **same Proton exit IP**, matching the
   Status **VPN IP** row (live-probed, so it should match the curl result exactly
   — any server, Secure Core included); the third returns your **real** IP,
   matching the Status **Your IP** row. Use `curl -4` for the real-IP comparison:
   the daemon probes Proton over IPv4, so a plain curl may report your IPv6.

---

## Edge cases

### Test E1 — Toggle mode while connected does NOT change the live session (known gap)

While connected in proxy, go to Settings, toggle **Connection mode** to
**Tunnel**, press `s`.
- **Expect:** `Settings saved!`, but the live session stays **proxy** — the
  daemon's `cmdSettings` only applies kill-switch changes to a live connection,
  never rebuilds the tunnel. `./pvpnctl status` still shows `Mode: proxy` and the
  curls still succeed, while the Settings row now reads `Tunnel` (pending). This
  is the exact source of a "Status says X, Settings says Y" mismatch. Only
  disconnect + reconnect applies the new mode.

### Test E2 — Unsaved toggle still affects the next connect

From disconnected (press `d` on Status to disconnect first), go to Settings,
toggle mode to **Proxy** but do **not** press `s`. Go to Servers and connect.
- **Expect:** the connection comes up **proxy** anyway — `connectDaemon` reads the
  live in-memory config, not the file. `./pvpnctl status` → `Mode: proxy`. The
  on-disk `config.toml` still shows the last saved value; quitting and relaunching
  the TUI without saving reverts Settings to the on-disk value.

### Test E3 — Save vs unsaved persistence

After E2 (proxy live, disk still tunnel), in Settings press `s`.
- **Expect:** `config.toml` now shows `mode = "proxy"`:
  ```bash
  grep -A1 '\[connection\]' "/Library/Application Support/pvpn/config.toml"
  ```
  This is what makes proxy survive a daemon/TUI restart (Tests 8–9).

### Test E4 — Protocol picker on a daemon connect

Disconnect. In Settings set **Protocol** to `WireGuard`, connect in tunnel mode.
- **Expect:** `./pvpnctl status` shows `Protocol: wireguard` (the TUI passes
  protocol on connect). Note: the Connection panel only shows the `Protocol` row
  in **tunnel** mode; in proxy mode it shows the proxy addresses instead, though
  `pvpnctl status` prints Protocol in both.

### Test E5 — Disconnect / reconnect in proxy

With proxy saved (E3), connect, press `d` on Status to disconnect, then reconnect
from Servers.
- **Expect:** each reconnect returns `Mode: proxy` with the same
  `127.0.0.1:1080` / `127.0.0.1:3128` listeners; both curls keep working;
  `proxy_active` resets near 0 between sessions.

### Test E6 — proxy → tunnel → proxy (mutual exclusion)

Disconnect. Settings → mode **Tunnel**, `s`, connect → verify `Mode: tunnel`,
Connection panel shows `Server IP` + `Protocol`, and a plain `curl -s
https://ifconfig.me` (no proxy) now shows the **Proton** exit IP (full system
tunnel). Disconnect. Settings → mode **Proxy**, `s`, connect → verify `Mode:
proxy` again and that the plain (no-proxy) curl goes **back to your real ISP IP**
while the SOCKS5/HTTP curls show Proton.
- This confirms the two modes are mutually exclusive: tunnel routes the whole
  system, proxy isolates per-app.

### Test E7 — Standalone (no daemon) + proxy selected → clear refusal

Quit the TUI. Stop the daemon (T1: Ctrl-C, or T3 `sudo pkill -f pvpnd`; confirm
`pgrep -fl pvpnd` is empty). Ensure disk mode is `proxy` (E3). Launch `./pvpn`
(now standalone — the socket dial fails). Log in if needed, pick a server,
connect.
- **Expect:** the Status view shows exactly:
  `Proxy mode needs the pvpnd daemon — start it, or set the connection mode to
  Tunnel.` No tunnel is attempted.

### Test E8 — Daemon restart picks up persisted mode

With disk mode = `proxy` (E3) and no live connection, restart the daemon
(T1 foreground as in Setup). Then from T3:
```bash
./pvpnctl connect fastest
./pvpnctl status           # expect Mode: proxy
```
- The restarted daemon loaded `mode="proxy"` at startup, so an empty-mode connect
  resolves to proxy. You can also force it explicitly:
  `./pvpnctl connect --mode proxy fastest`. Re-run the three curls from Test 1.

### Test E9 — Auto-connect with proxy mode

Disconnect and stop the daemon. In the TUI Settings enable **Auto connect** and
set mode **Proxy**, press `s`. Quit the TUI. Start the daemon fresh (T1) and
watch its log for `Auto-connecting to …`.
- **Expect:** the daemon auto-connects in proxy (it uses the on-disk
  `Connection.Mode`). `./pvpnctl status` → `Mode: proxy`; the curls succeed.
  (If an auto-connect *profile* is set, the profile's own mode wins — clear
  `auto_connect_profile` or ignore it for this check.)

---

## Risks / known gaps

- **Toggle-while-connected has no live effect (E1).** Changing mode (or protocol)
  in Settings while connected updates only the pending config. Only
  disconnect+reconnect applies it. **Status is authoritative for the live
  session.** (Candidate UX fix: hint "applies on next connect," or offer to
  reconnect.)
- **Two config copies.** The TUI holds its own in-memory config (mutated by
  toggles, saved by `s`); the daemon reloads from disk on connect/settings. The
  connect *mode* comes from the TUI request, but proxy *listen addresses* and
  daemon auto-connect mode come from the on-disk file — so `s` matters for
  restart/auto-connect, not for the immediate TUI connect (Tests E2/E3).
- **`VPN IP` / `Your IP` are live probes** of Proton's `/vpn/v1/location`, so the
  `VPN IP` row should match the proxy-curl exit exactly (any server, Secure Core
  included). The legacy `exit_ip` field stays in `--json` for back-compat but is
  no longer shown in the TUI.
- **Stale daemon/binaries.** A daemon left running serves the binary and the mode
  it loaded at its start. Always `sudo pkill -f pvpnd` and restart after
  `make build`.
- **Proxy is loopback-only** — never reachable off-box, which is what gives the
  per-app isolation the no-proxy curl verifies. If a proxy curl hangs, check the
  daemon log for connect/relay messages.

## Key files

- `internal/tui/app.go` — `connectDaemon` (sends mode/protocol),
  daemon-vs-standalone, standalone proxy refusal
- `internal/daemon/daemon.go` — `cmdConnect`, `resolveMode`, `doConnect`,
  `cmdStatus`, `cmdSettings`, `doAutoConnect`
- `internal/tui/settings.go` — mode toggle + save/notify
- `internal/tui/dashboard.go` — Status Connection/Live panels (proxy fields)
- `internal/config/config.go`, `paths_darwin.go` — proxy defaults, macOS mode
  default, Save/Reload, paths
