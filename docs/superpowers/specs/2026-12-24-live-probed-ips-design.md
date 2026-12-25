# Live-Probed IPs in the Status Panel — Design

**Date:** 2026-12-24
**Status:** Design — **spec review Approved** (2026-12-24); pending user review → implementation plan
**Author:** Patrick McBreen + Claude (subagent-driven)
**Branch:** `feat/tui-live-ips`

## Goal

Replace the connected Status panel's **listed "Exit IP"** row — which shows the IP Proton
*publishes* for the server and does **not** reliably match what the internet actually sees —
with two **live-probed** rows:

- **Your IP** — what the open internet sees for your non-VPN traffic (the address a browser
  that bypasses the proxy reports).
- **VPN IP** — what sites see for traffic that goes through the VPN (the real observed egress).

Both are sourced from Proton's own `/vpn/v1/location` endpoint. The inaccurate listed exit IP
is removed from the display.

## Motivation / context

The current "Exit IP" (`internal/tui/dashboard.go:187`, `internal/tui/status.go:569`) is read
straight from the Proton server-list metadata: `connection.go:634` sets
`ConnectionInfo.ExitIP = ps.ExitIP` where `ps` is the chosen `api.PhysicalServer`
(`internal/api/types.go:137`), and `fillLiveStats` copies it into `StatusData.ExitIP`
(`daemon.go`). Its own comment already warns it "may differ from the observed public IP"
(`connection.go:57`).

Observed in the field (US-CA#887): the panel showed `79.127.185.164` (WHOIS: a CDNEXT San Jose
hosting block Proton rents), while a browser routed through the proxy actually egressed from
`185.98.169.79` (WHOIS: `PV-SL-HOSTED-San-Jose`, a ProtonVPN-owned block) — same location,
different address. The listed value is metadata, not an observation, so it is misleading as an
"Exit IP."

Proton already exposes the ground truth: `api.Client.GetLocation(ctx)` →
`GET /vpn/v1/location` → `LocationResponse{IP, Country, ISP, …}` (`internal/api/client.go:662`,
`internal/api/types.go:286`). It returns the IP **Proton observes for the caller**, over
whatever network path the request took. That path is what makes this feature work.

## Key insight: the probe source is mode-dependent

Host routing differs by connection mode, and that difference is exactly what lets a single
endpoint report two different addresses:

- **Proxy mode** — host traffic is **direct** (no kill switch, no route takeover). The proxy's
  WireGuard runs in-process on a gVisor netstack; `conn.LatencyNet()` returns that
  `*netstack.Net`, and the local SOCKS5/HTTP server dials through it.
- **Tunnel mode** — host traffic is routed through a real OS `utun` interface and sealed by the
  kill switch. There is **no netstack**: `conn.currentNet()` / `conn.LatencyNet()` return `nil`
  (`connection.go:196`, `:242`).

So a `GetLocation` call resolves differently depending on which path it takes:

| Row | Proxy mode | Tunnel mode |
|-----|-----------|-------------|
| **Your IP** (real) | **live** — `GetLocation` over the direct host transport | **cached** — captured just before the kill switch comes up; shown marked `(before connect)` |
| **VPN IP** (egress) | **live** — `GetLocation` dialed *through the netstack* | **live** — `GetLocation` over the host transport (already tunneled) |

In proxy mode the host path gives the real IP and the netstack path gives the VPN IP. In tunnel
mode the host path *is* the tunnel (so it gives the VPN IP), and the direct path is sealed — so
the real IP can only come from a capture taken **before** connecting. This matches the
resolved decision below.

A bonus: because the VPN IP is a real observation through the tunnel, it is correct even for
Secure Core, where the listed exit IP was also unreliable.

## Scope

**In scope:**
- An `api.Client` seam to run a `GetLocation` over an alternate (netstack) dialer while
  preserving the client's pinned-host rewrite, headers, and app-version.
- Daemon-side probe state and logic: pre-connect real-IP capture, post-connect VPN/real-IP
  probes, a periodic self-healing re-probe, all async and non-blocking for `cmdStatus`.
- New IPC `StatusData` fields (`your_ip`, `vpn_ip`, `your_ip_pre_connect`, an `ip_probing`
  flag) and their serialization.
- TUI: drop the listed Exit IP row from both the dashboard "Live" panel and the full Status
  view; render Your IP / VPN IP with per-mode behavior and the `(before connect)` marker; show
  `checking…` / `—` states.
- i18n for the new strings (en/de test-enforced; fr best-effort), retiring `status.exit_ip`.
- Unit tests throughout, with the network mocked via an injected location function.

**Out of scope (YAGNI):**
- Displaying `Country`/`ISP` from the location response (we use only `IP`).
- Any third-party IP-echo service.
- A manual IPC "re-probe now" command (the periodic self-heal makes it unnecessary — see
  [Lifecycle](#lifecycle)).
- Country/flag enrichment, geo-mismatch warnings, DNS-leak checks (possible later work).
- Changing tunnel-mode or proxy-mode networking behavior in any way; this is observation only.

**Unchanged:** the connection/teardown flow and `connection.go` networking (we only *read*
`conn.LatencyNet()`); the transient Status states; the Servers/Settings/Profiles tabs; the
`exit_ip` IPC field (kept for back-compat, see [Data model](#data-model--ipc)).

## Resolved decisions

1. **Tunnel-mode "Your IP" → cache the pre-connect value** (user choice). Captured at the top
   of the connect flow, before the kill switch seals direct traffic; displayed with a
   `(before connect)` marker so it is never mistaken for a live reading. In proxy mode the real
   IP is probed live.
2. **IP source → Proton's own `/vpn/v1/location`** (user choice). No third party is ever
   queried; Proton already carries the traffic, so this adds no new party to trust.
3. **Through-the-tunnel VPN-IP probe (proxy mode) → netstack-dialed `GetLocation`** (design
   recommendation), reusing the API client's pinned Proton IPs and simply swapping the dialer.
   Rejected alternative: routing the probe through the local SOCKS5/HTTP proxy — maximally
   faithful but couples the probe to the proxy server being up and adds a dialing hop; the
   netstack path is more direct and reuses the same machinery as the latency probe.
4. **Refresh → periodic self-healing re-probe** (design refinement of the "`r` re-triggers"
   idea floated during brainstorming). A low-frequency re-probe (default 60s), sibling to the
   latency loop, keeps values fresh and automatically retries a failed probe **without a
   reconnect** — which was the real goal of the manual trigger — with no new IPC command and no
   special `r` wiring. The `r` key remains a display refresh showing the latest cached values.

## Design detail

### API seam

Add to `internal/api`:

```go
// GetLocationVia runs GetLocation but dials the (pinned) Proton API host through
// the supplied dialer instead of the client's default transport. Used to observe
// the VPN egress IP by sending the location request through the tunnel's netstack.
// The dialer MUST see the already-pinned "ip:port" address: GetLocationVia applies
// the client's pinned-host rewrite first, then calls dial with the pinned target.
func (c *Client) GetLocationVia(ctx context.Context,
    dial func(ctx context.Context, network, addr string) (net.Conn, error)) (*LocationResponse, error)
```

Implementation: build a one-off `*http.Transport` cloned from `c.transport` config (same TLS,
timeouts, app-version/header injection via the existing request path) whose `DialContext` wraps
`dial` with the **same pinned-host rewrite** `c.transport.DialContext` already performs
(`client.go:106-120`). This is the main implementation risk: the pinning rewrite must be
preserved, or TLS SNI/cert validation against `api.protonvpn.ch` will fail. The plan must factor
the existing rewrite so both the default transport and `GetLocationVia` share it (no copy-paste).

`GetLocation` (default transport) is unchanged and used as-is for the direct/host-path reads.

### Daemon probe state

On the `Daemon` struct, guarded by `d.mu`, alongside `rates`/`latencyMS`:

```go
yourIP           string    // real IP (direct path, or pre-connect capture in tunnel mode)
yourIPPreConnect bool      // yourIP was captured before connect (tunnel mode) — show marker
vpnIP            string    // observed VPN egress IP
ipProbing        bool      // an initial probe is in flight (drives "checking…")
ipProbedAt       time.Time // last successful probe, for the staleness re-probe
```

All reset at the top of `doConnect` (where `d.latencyMS = 0` is reset today, `daemon.go:869`).

### Lifecycle

**Injectable seam for tests.** Probing goes through function fields on the daemon (defaulting to
the real implementations) so unit tests inject a fake without touching the network:

```go
locate    func(ctx context.Context) (string, error)                 // direct GetLocation → IP
locateVia func(ctx context.Context, conn *vpn.Connection) (string, error) // netstack GetLocationVia → IP
```

**Pre-connect capture (both modes, start of `doConnect`).** Before the kill switch / routes go
up, kick a best-effort `d.locate` with a short timeout (default 3s). On success store
`yourIP` + `yourIPPreConnect = true`. It runs concurrently with the existing pre-tunnel API work
(server selection, certificate) and the connect path does **not** block on it. If it loses the
race to the kill switch or fails, `yourIP` stays empty (renders `—`); in tunnel mode this is the
only chance, so the row shows `—` for the session. (Proxy mode will immediately refresh it live;
see next.)

**Post-connect probe (kicked where `go d.probeLatencyLoop(conn)` starts, `daemon.go:1002`).**
Set `ipProbing = true`, then async:
- **Proxy mode:** `d.locate` → `yourIP` (live, clears `yourIPPreConnect`); `d.locateVia(conn)`
  → `vpnIP`.
- **Tunnel mode:** `d.locate` → `vpnIP` (host path is tunneled); `yourIP` keeps the pre-connect
  capture.

Clear `ipProbing` once the initial results (or failures) are in; set `ipProbedAt` on success.

**Periodic self-heal.** A re-probe every `ipProbeInterval` (default 60s) — either a sibling
ticker or folded into `probeLatencyLoop` at a 1-in-N cadence — repeats the mode-appropriate
probes so a value that failed or changed self-corrects without a reconnect. Tunnel-mode `yourIP`
is **not** re-probed (no direct path); it stays the pre-connect value.

**`cmdStatus` never blocks.** `fillLiveStats` reads the cached fields under `d.mu.RLock` and sets
`data.YourIP`, `data.VPNIP`, `data.YourIPPreConnect`, `data.IPProbing`. It continues to set
`data.ExitIP` (listed) for JSON back-compat.

### Data model / IPC

`internal/ipc/protocol.go` `StatusData` gains:

```go
YourIP           string `json:"your_ip,omitempty"`
VPNIP            string `json:"vpn_ip,omitempty"`
YourIPPreConnect bool   `json:"your_ip_pre_connect,omitempty"`
IPProbing        bool   `json:"ip_probing,omitempty"`
```

`ExitIP` (`exit_ip`, the listed value) is **kept** in the struct/JSON for back-compat but no
longer rendered by the TUI. (This fork has only the user as a JSON consumer, so this is
low-risk; keeping it avoids churn and preserves `pvpnctl status --json` shape.)

### TUI

Both render sites — `dashboard.go` "Live" panel (`:187`) and `status.go` full view (`:569`) —
drop the `status.exit_ip` row and render, connected-only (same gating as the old exit-IP row):

- **VPN IP** row — always, when connected. Value = `m.vpnIP`, or `checking…` while
  `m.ipProbing` and empty, or `—` when empty and not probing.
- **Your IP** row — always, when connected. Same state logic on `m.yourIP`; when
  `m.yourIPPreConnect` is set (tunnel mode), append a dim `(before connect)` marker.

Model fields `m.yourIP`, `m.vpnIP`, `m.yourIPPreConnect`, `m.ipProbing` are set from
`StatusData` in `status.go` (where `m.exitIP = data.ExitIP` is set today, `:202` and `:320`).
`m.exitIP` and its assignments are removed.

Order: VPN IP then Your IP (the VPN egress is the headline for a VPN client).

### i18n

`internal/i18n` bundles gain `status.vpn_ip`, `status.your_ip`, `status.ip_checking`
(`"checking…"`), `status.ip_before_connect` (`"before connect"`). `status.exit_ip` is retired
(removed from bundles and from the enforced-key list at `status.go:583` / the i18n key test).
en + de are test-enforced; fr best-effort, matching the Tier-1 precedent.

### Error / edge handling

- Any `GetLocation` failure or timeout → the field stays empty → `—`; the self-heal retries.
- Pre-connect capture lost/failed in tunnel mode → `Your IP` = `—` for the session.
- Disconnected / transient states → rows not shown (unchanged gating).
- Secure Core → `VPN IP` is a true observation, so it is correct (improvement over listed IP).

### Privacy

- Only Proton's `/vpn/v1/location` is ever queried. The real IP is sent only to Proton, which
  already observes it from the connection; no third party and no name/email are involved.
- Probe results live in daemon memory only. The user's **real IP is never written to the log
  file** (neither the pre-connect capture nor a proxy-mode live read). The VPN IP may appear in
  debug-level logs only.

## Testing strategy

Network is always mocked via the injected `locate` / `locateVia` seam; no test hits Proton.

- **Mode→source mapping:** given mode + fake location funcs, the daemon populates
  `(yourIP, vpnIP, yourIPPreConnect)` correctly for proxy and tunnel.
- **Pre-connect capture:** tunnel-mode connect records `yourIP` with `yourIPPreConnect = true`;
  a failing capture leaves `yourIP` empty.
- **Async cache / non-blocking:** `fillLiveStats` surfaces cached values; `IPProbing` reflects
  the in-flight window; `cmdStatus` does not call the network.
- **Self-heal:** a first probe that errors, then succeeds, updates the cached value.
- **API seam:** `GetLocationVia` applies the pinned-host rewrite before dialing (fake dialer
  asserts it receives the pinned `ip:port`, and the parsed IP round-trips).
- **IPC round-trip:** `your_ip` / `vpn_ip` / `your_ip_pre_connect` / `ip_probing` serialize and
  deserialize; omitempty behaves.
- **TUI render:** rows present when connected; VPN-then-Your order; `(before connect)` marker in
  tunnel mode only; `checking…` and `—` states; **no** Exit IP row.
- **i18n:** new keys present (en/de); `status.exit_ip` gone from the enforced list.

## Key files

- `internal/api/client.go`, `internal/api/types.go` — `GetLocationVia`, shared pinning rewrite.
- `internal/daemon/daemon.go` — probe state, pre-connect capture, post-connect + self-heal
  probes, `fillLiveStats`, injectable seam.
- `internal/ipc/protocol.go` — new `StatusData` fields.
- `internal/tui/status.go`, `internal/tui/dashboard.go` — model fields, render sites, drop
  exit IP.
- `internal/i18n/*` — new keys; retire `status.exit_ip`.
- `internal/vpn/connection.go` — read-only use of `LatencyNet()`; expected unchanged.

## Risks / open items for the plan

- **Pinned-host rewrite reuse** is the sharp edge: `GetLocationVia` must share the exact rewrite
  the default transport uses, or TLS to `api.protonvpn.ch` fails through the tunnel.
- **Pre-connect race:** best-effort capture may occasionally lose to the kill switch; accepted
  (renders `—`). If it proves flaky in practice, a follow-up could capture the real IP
  opportunistically while disconnected.
- **Proxy mode without a server list / rate limits:** `GetLocation` shares the API client and
  its rate limiting; probes are infrequent (connect + 60s) and best-effort, so this is low-risk,
  but the plan should confirm probes never contend with connect-critical API calls.

### Notes from spec review (fold into the plan)

Three plan-level details surfaced by the spec review (all advisory; the spec was approved):

- **Do not reuse the non-empty copy guard for the new fields.** `status.go:320` currently copies
  `ExitIP` only when non-empty (`if msg.stats.ExitIP != "" { m.exitIP = … }`) to avoid flicker.
  `yourIP`/`vpnIP` must instead copy through an *empty* value, or a cleared/failed probe could
  never surface as `—`. The plan copies the new fields unconditionally (and lets the render logic
  decide `checking…` vs `—` vs value).
- **Register the new labels in `statusLabelKeys`** (`status.go:580-585`): retire `status.exit_ip`
  *and* add `status.vpn_ip` / `status.your_ip` so the label column is width-correct (matters for
  longer German strings).
- **Order the reset before the pre-connect capture** at the top of `doConnect`: the field reset
  (where `d.latencyMS = 0` is reset, `:869`) must precede the best-effort capture kick, or the
  captured `yourIP` would be immediately wiped.
