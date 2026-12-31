# Richer TUI — Tier 1 manual test checklist

Manual, on-device verification for the `feat/richer-tui-tier1` branch (PR #10).
These are the checks that CI and automated review can't cover — they need a real
terminal and a live Proton connection. Run them before merging PR #10.

> **Everything in this branch is in the `pvpn` client only — the `pvpnd` daemon
> is unchanged.** You do **not** need to rebuild, restart, or touch the daemon,
> and you won't drop any connection. Just build and run the new `pvpn` from the
> checkout; it talks to your existing running daemon over the socket.

## Setup (once)

```bash
cd /Users/patrickmcbreen/Projects/protonvpn-cli
git checkout feat/richer-tui-tier1
make build            # builds ./pvpn ./pvpnd ./pvpnctl in the repo root
```

Run the **new** binaries with the `./` prefix (`./pvpn`, `./pvpnctl`) so you're
testing this build, not the old `/usr/local/bin` copies. No `sudo` needed — an
admin account is all the daemon socket requires.

Safety net (shouldn't be needed — nothing here touches networking): if the
network ever gets wedged, `sudo ./pvpn-recover-macos.sh`.

---

## Test A — Daemon dashboard (the main event)

1. Connect in tunnel mode (the macOS default):
   ```bash
   ./pvpnctl connect fastest
   ```
2. Open the UI: `./pvpn` — it lands on the **Status** tab. (If it shows a login
   screen, log in yourself; a saved session should skip this.)
3. Generate traffic so the graph has something to draw (second terminal):
   ```bash
   curl -o /dev/null "https://speed.cloudflare.com/__down?bytes=100000000"
   ```

Pass if:

- [ ] **Header strip**: connection badge, server + country flag, ticking duration.
- [ ] **Throughput graph** starts on "Waiting for traffic…" then fills with
      braille lines — a strong `↓` download line while curl runs (`↑` upload
      stays low, expected), current rates labelled above, a rate scale
      (e.g. `6M`/`512K`) down the side.
- [ ] **No literal `NaN`** anywhere, and **no stray dates** along the bottom axis.
- [ ] **Latency sparkline** next to the latency row, animating.
- [ ] Two panels side by side — **Connection** (server IP, protocol, mode) and
      **Live** (VPN IP, Your IP, byte totals).

## Test B — Resize / compact fallback

- [ ] Drag the terminal wider/narrower — panels and graph reflow; nothing spills
      past the bottom footer line.
- [ ] Shrink it small (narrow and short) — it switches to a single-column
      **compact card**, still no overflow.

## Test C — Footer hotkey bar

- [ ] Status (connected) reads: `Ctrl+C close UI (VPN stays up) · d disconnect · r refresh`.
- [ ] Switch tabs (`2` Servers, `3` Settings, `4` Profiles) — footer present on each.
- [ ] Press `d` to disconnect; on Status the footer now offers `d back` (no
      disconnect/refresh). Reconnect with `./pvpnctl connect fastest` afterward.

## Test D — Ctrl+C leaves the VPN up

- [ ] With the UI open and connected, press `Ctrl+C`. The UI closes.
- [ ] `./pvpnctl status` still says **Connected**.
- [ ] Reopen `./pvpn` — straight back to the live dashboard.

## Test E — Proxy mode variant

```bash
./pvpnctl connect fastest --mode proxy
./pvpn
```

- [ ] Connection panel shows **SOCKS5** (`127.0.0.1:1080`) and **HTTP**
      (`127.0.0.1:3128`) listener addresses.
- [ ] Kill switch shows **n/a** (proxy mode has none).
- [ ] Throughput graph still works (drive traffic with
      `curl --proxy socks5h://127.0.0.1:1080 https://ifconfig.me` or a browser
      pointed at the proxy).

Return to tunnel afterward: `./pvpnctl connect fastest`.

## Test F — German locale

- [ ] Open `./pvpn`, press `3` (Settings), change **Language → Deutsch**.
- [ ] Footer hints and panel titles switch to German immediately. (Set it back
      to English/Auto when done.)

## Optional / skip on macOS — standalone mode

Standalone (`pvpn` with no daemon) is really the Linux-without-a-daemon path; on
macOS the tunnel needs root, so it's awkward to exercise here and it's already
covered by unit tests. Skip unless you specifically want it (it means stopping
the launchd daemon first).

---

## Also still owed (not part of this branch)

Carried over from earlier milestones, for whenever you get to them:

- M4: live NAT-PMP port on a real Proton P2P server + an external prober /
  BitTorrent run; port-change-on-reconnect relay retarget.
- M2: the §14 leak / kill-switch / sleep-wake checklist (root + live Proton).
- M3: live-daemon profiles / live-stats / save-as-profile round-trip.

## Result

Report which boxes passed. If anything in the dashboard, graph, footer, proxy
view, or locale looks off, capture what you saw (screenshot or description) so it
can be fixed on the branch **before** PR #10 is merged.
