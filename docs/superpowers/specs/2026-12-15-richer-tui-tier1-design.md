# Richer TUI — Tier 1 Design

**Date:** 2026-12-15
**Status:** Design — **spec review Approved** (2 iterations); pending user review → implementation plan
**Author:** Patrick McBreen + Claude (subagent-driven)
**Branch:** `feat/richer-tui-tier1`

## Goal

Make the pVPN terminal UI feel live and informative — btop/abtop-inspired — by turning the
connected **Status** view into a compact dashboard with a live throughput graph, a latency
sparkline, reorganized info panels, and a persistent footer hotkey bar. Scope is **Tier 1
only**; Tier 2 and Tier 3 are explicitly out (see [Scope](#scope)).

This is net-new scope that came out of a UX discussion, not part of the original M0–M4
roadmap. It also folds in the earlier small "quit-hint / no-daemon" UX polish, which lands
as part of the footer.

## Motivation / context

The connected Status view today (`internal/tui/status.go`, `viewConnected`) is a single
centered ~50-column card of `label: value` rows, refreshed on a 2s tick. It already shows
mode, server, country, IP, duration, route, port-forward, traffic totals, and the M3 live
stats (rate, latency, exit IP, proxy-active) — but all as flat text, with no history and no
visual weight.

Most of the data is already flowing — **but note the actual paths, which the first spec draft
got wrong:**
- In **daemon mode**, rates/latency/exit-IP reach the model via the status **poll**, not the
  `stats-update` event. The event handler (`app.go` `handleDaemonEvent`, `case "stats-update"`)
  calls **only** `SetDaemonStats(RxBytes, TxBytes, Handshake)` — it drops the event's rate
  fields. Rates/latency arrive through `tickMsg → pollDaemonStatsCmd → daemonStatsMsg →
  SetDaemonRates` (in `StatusModel.UpdateDaemon`) and the one-shot `SetConnectedFromDaemon`.
- In **standalone mode**, the tick calls `conn.Stats()` → only byte counters + handshake
  (`vpn.PeerStats`); there is **no rate and no latency** from that path.

So Tier 1 is still **almost entirely presentation** (a rate-history buffer + new rendering, no
IPC/protocol change), but the design must push history samples at the correct points and must
treat the latency sparkline as daemon-only (see below).

The stack is favorable: the TUI is on Bubble Tea + Lip Gloss + `bubbles` (only `textinput`
used today), so panel composition is already available; only a chart library is new.

## Scope

**In scope (Tier 1):**
- A redesigned **connected** Status view: header strip + throughput panel + a two-column
  connection/live panel.
- A **live up/down throughput graph** (braille time-series) fed by a new rate-history buffer.
- A **latency sparkline** + current readout — **daemon mode only** (no standalone latency source).
- A **persistent footer hotkey bar** (app-level), carrying tab cues, context actions, the
  quit-hint ("Ctrl+C close UI — VPN stays up"), and a no-daemon indicator.
- Proxy-mode variant of the connection panel (SOCKS5/HTTP addresses; kill switch n/a).
- en/de/fr i18n for new strings (en+de test-enforced; fr best-effort — see [i18n](#i18n)).

**Out of scope (→ Tier 2, documented in `todo.md`):** gradient meters/gauges (server-load
bar, NetShield indicator, latency→quality gauge), the sortable `bubbles/table` Servers
refactor, panel reflow/presets.

**Out of scope (→ Tier 3, deferred by choice):** a full multi-panel btop-style dashboard
with reflowing regions and user-selectable presets.

**Unchanged by Tier 1:** the Servers, Settings, Profiles tabs (beyond gaining the footer and a
slightly smaller content height, and keeping their own in-view help); the login flow; the
transient Status states (connecting / reconnecting / error / disconnecting / disconnected) keep
today's centered card. Daemon↔TUI IPC protocol is unchanged (we consume existing fields only).

## Resolved decisions

1. **Graph rendering → `ntcharts`** (`github.com/NimbleMarkets/ntcharts` v0.5.2), a Bubble Tea /
   Lip Gloss-native chart library. Throughput uses `linechart/timeserieslinechart` (braille,
   `DrawBraille()`); the latency readout uses `sparkline` (block-based `▁▂▃`, **not** braille —
   a true braille single row would need a 1-high `timeserieslinechart`, unnecessary here). Core
   packages are **not** a `/v2` import path. The dependency is isolated behind our own thin
   wrapper (see [chart wrapper](#chart-wrapper)) so it is swappable and testable; a block-bar
   fallback is a one-file change. Alternatives considered: hand-rolled braille (zero deps, ~a
   day more code) and all-ASCII block bars (coarser).
2. **Placement → enrich the Status tab in place.** Keep the 4-tab model; the connected view
   becomes the dashboard. No new "Dashboard" tab.
3. **Ctrl+C behavior → footer-hint only.** The footer always shows "Ctrl+C close UI (VPN
   stays up)", and Ctrl+C still quits immediately (no double-press). Visibility removes the
   surprise without adding friction. The daemon-vs-standalone Ctrl+C semantics in `app.go`
   are unchanged.

## Design

### Connected Status layout

```
┌─ pVPN ───────────────────────────────────────── 14:32 ─┐
│ ● Connected    US-NY#42    🇺🇸 New York → 🇺🇸     2h 14m │
└─────────────────────────────────────────────────────────┘
┌─ throughput ────────────────────────────────────────────┐
│ ↓ 4.2 MB/s   ⡀⣀⣠⣴⣶⣶⣤⣀⡀⣀⣠⣴⣶⣶⣿⣿⣶⣤⣄⡀⢀⣀⣠⣤⣶⣶⣤⣀⡀     │
│ ↑ 0.3 MB/s   ⠀⡀⢀⣀⣀⡀⠀⠀⢀⣀⡀⠀⠀⢀⣀⣀⡀⠀⠀⢀⣀⡀⠀⠀⢀⣀⡀       │
└─────────────────────────────────────────────────────────┘
┌─ connection ──────────────┬─ live ───────────────────────┐
│ Server IP   185.2.3.4     │ Latency   12 ms  ▁▂▁▂▃▂▁ (*)  │
│ Protocol    WireGuard     │ Exit IP   185.2.3.4          │
│ Mode        Tunnel        │ Total ↓   8.1 GB   ↑ 420 MB  │
│ Kill switch on            │ Port fwd  51820 (TCP) relay  │
└───────────────────────────┴──────────────────────────────┘
 1 Status   2 Servers   3 Settings   4 Profiles
 Ctrl+C close UI (VPN stays up) · d disconnect · r refresh
```
`(*)` latency row + sparkline appear in daemon mode only.

- **Header strip** — state badge, server name, entry→exit route (flags), duration; clock at the
  right. Reuses existing state/badge styling.
- **Throughput panel** — dual-series braille line chart (download + upload) with the current
  rates labeled at the left. Fed by the rate-history buffer; width-aware.
- **Connection panel** (left) — Server IP, Protocol, Mode, Kill switch. In **proxy mode** this
  shows SOCKS5 and (if set) HTTP addresses and "kill switch n/a" instead, matching today's rows.
- **Live panel** (right) — Latency (+ sparkline, daemon only), Exit IP, session Totals (↓/↑),
  Port forward status. Proxy mode adds the proxied-connection count.
- **Footer** — see [footer](#footer-hotkey-bar).

Panels are titled, rounded-border Lip Gloss boxes composed with `JoinVertical` /
`JoinHorizontal`, sized to the terminal (see [layout](#layout--sizing)).

### Rate-history buffer

A new small ring-buffer type (pure, unit-tested), e.g. `internal/tui/ratehist.go`:

```go
type rateHistory struct {
    rx, tx, lat []float64 // most-recent-last, capped to capacity
    cap         int
}
func (h *rateHistory) push(rx, tx, lat float64) // append, evict oldest past cap
func (h *rateHistory) series() (rx, tx, lat []float64)
func (h *rateHistory) resize(cap int) // when the panel width changes
```

- Capacity tracks the throughput panel's inner width (one sample per column), re-sized on
  resize (see below). A sensible default (e.g. 120) covers wide terminals.
- `StatusModel` gains a `hist rateHistory` field; `SetDisconnected` clears it; history is
  **kept** across a reconnect.

**Where samples are pushed (one fresh sample per ~2s per mode):**
- **Daemon mode:** in `StatusModel.UpdateDaemon`, in the `daemonStatsMsg` handler — i.e.
  immediately after `SetDaemonRates`/`SetConnectedFromDaemon` applies a fresh poll. (Do **not**
  push on the generic `tickMsg` in daemon mode: the fresh poll has not returned yet, so it would
  record the previous poll's rates. Do **not** push on the `stats-update` event: it carries only
  byte counters.)
- **Standalone mode:** in `StatusModel.Update`, in the `tickMsg` handler — after `conn.Stats()`
  and `rateFromDelta` compute the throughput for this interval. Latency stays empty here.

### Rate source (throughput in both modes; latency daemon-only)

- **Daemon mode:** use `RxRate`/`TxRate`/`LatencyMS` as supplied (already daemon-averaged).
- **Standalone mode:** compute **throughput** from byte-counter deltas using **real elapsed
  time** (a stored `lastSampleAt time.Time` delta, not a hardcoded 2s) —
  `rateFromDelta(prev, now PeerStats, dt) (rxRate, txRate)`, a pure/testable helper that handles
  first-sample (no prev) and non-monotonic counters. This is the **standalone-only** mechanism:
  the daemon always supplies M3 rates, so its push uses `SetDaemonRates` directly and we do
  **not** delta-fallback in daemon mode.
- **Latency has no standalone source:** `conn.Stats()` returns only Rx/TxBytes + LastHandshake
  (`vpn.PeerStats`), and `m.latencyMS` is set only from the daemon. So the **latency sparkline
  and latency row are daemon-only**; in standalone they are omitted. Throughput populates in
  both modes.

### Chart wrapper

A thin wrapper (`internal/tui/chart.go`) isolates `ntcharts` behind our own functions so the
dependency is confined:

```go
// renderThroughput draws a dual-series (down/up) braille line chart sized w×h
// using ntcharts timeserieslinechart.DrawBraille.
func renderThroughput(down, up []float64, w, h int) string
// renderSparkline draws a single-series block-based (▁▂▃) sparkline of width w
// using ntcharts sparkline.
func renderSparkline(vals []float64, w int) string
```

ntcharts does its own width-fit/scaling, so these are near pass-throughs with little of our own
logic to assert. **The genuinely unit-testable shaping lives in `ratehist`** (cap=width,
push/evict/resize ordering, empty/one-sample, `series()` order) plus any small `normalize`
helper — tests target those, not braille/block pixels. If ntcharts is later swapped for
hand-rolled bars, only `chart.go` changes.

### Footer hotkey bar

A new app-level component (`internal/tui/footer.go`), rendered by `App.View()` on every
authenticated screen:

```go
type footerContext struct {
    view        View
    statusState string // StatusModel.state: connected/connecting/error/disconnected/...
    daemonMode  bool
}
func renderFooter(w int, ctx footerContext) string
```

- **Must be state-aware**, because the `d` binding differs by Status sub-state: when connected
  `d` disconnects, but on the error/disconnected card `d` goes *back to servers* (status.go
  ~260-276). A fixed "d disconnect" footer would be wrong there. The footer therefore receives
  `statusState`.
- To avoid duplication/contradiction, the per-card help lines currently rendered inside the
  transient Status views (`status.help_connected`, `help_error`, `help_reconnecting`,
  `help_disconnected`, etc. — status.go:405, 414-417, 430-432, 451) are **consolidated into the
  footer** and removed from the cards. **Only the Status card hints move** — Servers / Settings /
  Profiles keep their own in-view help. The now-unused `status.help_*` keys may be left in place
  (harmless — `TestStringsFit` skips absent keys and `TestGermanComplete` ignores extras) or
  deleted; the plan author decides.
- **No-daemon indicator:** when `!daemonMode` (standalone fallback), the footer shows a short
  "standalone — run pvpnd for background VPN" note, surfacing the earlier UX gap.
- The footer self-truncates to width `w`.

### Layout / sizing

- **Preserve the existing one-row safety margin.** Today `StatusModel`'s height is set from
  `contentHeight()` (= terminal − `navHeight`; `navHeight = 3`), each Status view renders into
  `lipgloss.Place(m.width, m.height-1, …)` (status.go:333, 409, 419, 435, 444, 454), and
  `App.View()` stacks `nav` above it — so total = nav(3) + (contentHeight − 1) = `m.height − 1`,
  leaving one spare bottom row.
- **Account for the footer in exactly one place.** Introduce `footerHeight = 1` and subtract it
  **only in `contentHeight()`** (now `terminal − navHeight − footerHeight`). The per-view
  `lipgloss.Place(m.width, m.height-1, …)` stays **unchanged**; `App.View()` appends the 1-line
  footer below the content. Net: nav(3) + (contentHeight − 1) + footer(1) = `m.height − 1`, so
  the one-row margin is preserved and nothing overflows. Do **not** also subtract `footerHeight`
  inside the views, and the dashboard (sized from `contentHeight()`) must not try to reclaim the
  spare row.
- The two bottom panels split the width (connection ~left half, live ~right half) via
  `JoinHorizontal`.
- **Graceful degradation:** below a minimum width/height threshold (e.g. width < 60, or height
  too small for all panels + nav + footer), fall back to the current compact centered card
  (plus footer). The threshold is a pure decision function, unit-tested.
- **Resize:** handled on `WindowSizeMsg`, which already calls `a.status.SetSize(width,
  contentHeight())` (app.go:218-221). The concrete history resize lives **inside
  `StatusModel.SetSize`**, which computes the throughput panel's inner width (full width minus
  borders) and calls `hist.resize(innerWidth)`.

### Theme additions

`internal/tui/theme.go` gains: a panel-title style, a download-series color, an upload-series
color, and a sparkline color — chosen to sit in the existing palette (reuse `ColorPrimary` /
`ColorAccent` / `ColorFgDim` / `StyleDim` / `StyleBadgeSuccess` where possible; add at most a
couple of new color constants). No palette overhaul.

### i18n

New strings, e.g. panel titles `status.panel_throughput` / `status.panel_connection` /
`status.panel_live`, footer labels (`footer.close_ui`, `footer.disconnect`, `footer.back`,
`footer.refresh`, `footer.standalone`), and any "waiting for traffic" text.

- Add keys to **en + de** — `TestGermanComplete` (i18n_test.go:100) enforces **de ⊇ en** and
  will fail otherwise.
- **fr is best-effort:** the parity test allows French to be partial (fr is already one key
  behind en/de). Translate the new keys for fr too, but CI does not block on it.
- New footer strings are not covered by `TestStringsFit`/`fitLimits` (i18n_test.go:157) unless
  added — acceptable here because the footer self-truncates; add fit limits only if we want them
  guarded.

### Edge cases / error handling

- **No data yet (just connected):** graph renders an empty/flat baseline with a dim "waiting for
  traffic" label; info panels show what is known, omit unknowns (as today).
- **Standalone:** throughput graph works (rate-from-delta); latency row + sparkline omitted.
- **Old daemon (pre-M3, unlikely):** zero rates → flat throughput graph (no daemon-mode
  delta-fallback); no `ExitIP`/latency → omit those rows.
- **Proxy mode:** connection panel shows proxy addresses; live panel adds proxied-connection
  count; no kill-switch row.
- **Transient Status states:** keep the centered card; footer shows the correct state-specific
  hints (consolidated). `d` means "back" there, not "disconnect".
- **Very small terminal:** compact-card fallback (above).
- **Braille-unfriendly terminal:** acceptable risk — braille (U+2800) renders in modern
  terminals (iTerm2, etc.); the wrapper makes a block-bar fallback a one-file change.

## File structure

**New:**
- `internal/tui/ratehist.go` — rate-history ring buffer + `rateFromDelta`/`normalize` (+ `_test.go`).
- `internal/tui/chart.go` — ntcharts wrapper: throughput (braille) + sparkline (block) (+ `_test.go` for the small shaping we own).
- `internal/tui/footer.go` — state-aware footer hotkey bar (+ `_test.go`).
- `internal/tui/dashboard.go` *(optional split)* — connected-view panel composition, to keep
  `status.go` focused; or it stays in `status.go` if readable.

**Modified:**
- `internal/tui/status.go` — `viewConnected` redesign; `hist` field + push in the `daemonStatsMsg`
  (daemon) and `tickMsg` (standalone) handlers; `rateFromDelta` + `lastSampleAt` for standalone;
  `SetDisconnected` clears history; `SetSize` does `hist.resize`; remove per-card help lines
  (moved to footer); keep transient card layouts.
- `internal/tui/app.go` — reserve `footerHeight`, render the state-aware footer in `View()`,
  subtract `footerHeight` in `contentHeight()`, pass `footerContext` (view + status state +
  daemonMode); small-terminal fallback.
- `internal/tui/theme.go` — new styles/colors.
- `internal/i18n/locales/{en,de,fr}.toml` — new keys (en+de mandatory, fr best-effort).
- `go.mod` / `go.sum` — add `ntcharts` v0.5.2.
- `docs/usage.md`, `README.md` — note the footer/quit behavior; refresh the TUI screenshot(s).

## Testing strategy

TDD, consistent with the codebase's pure-function test style:
- **ratehist:** push/evict/cap, resize (grow/shrink), `series()` ordering, empty/one-sample. Pure.
- **rateFromDelta:** normal, zero-delta, first-sample (no prev), non-monotonic counter, real `dt`
  from timestamps (not the 2s constant). Pure.
- **footer:** text per (`view`, `statusState`, `daemonMode`) — connected vs error/disconnected
  (`d` = disconnect vs back), standalone note, width truncation. Pure.
- **layout decision:** compact-fallback threshold function. Pure.
- **chart wrapper:** only the small shaping we own (if any); ntcharts rendering itself is not
  asserted.
- **i18n:** `TestGermanComplete` parity (en+de); confirm fr keys added (not gating).
- **Non-regression:** existing `status_livestats_test.go`, `portdisplay_test.go`, `keys_test.go`
  stay green; transient-state card layouts intact.
- **Manual (owed to Patrick):** visual check on iTerm2 (macOS) **and** a Linux terminal —
  throughput graph updates live (daemon + standalone), latency sparkline moves (daemon),
  panels reflow on resize, compact fallback at small sizes, proxy-mode variant, footer hints
  correct per state, no-daemon note in standalone, braille renders; **also eyeball Servers /
  Settings / Profiles** since `contentHeight()` shrank by one row.

## Dependencies

- `github.com/NimbleMarkets/ntcharts` v0.5.2 (core packages `linechart/timeserieslinechart` +
  `sparkline`; not `/v2`). Goes through `go mod tidy`, `govulncheck`, and `golangci-lint` on both
  Linux and darwin GOOS. (Its own min-Go version wasn't confirmed from the registry page; the
  repo's `go 1.26.x` is almost certainly fine — verify at `go get` time.)
- No other new deps (`bubbles` table/progress are Tier 2).

## Success criteria

- Connected Status shows: header strip, a live-updating dual-series **throughput graph**, a
  **latency sparkline (daemon mode)**, reorganized connection/live panels, and a **persistent
  footer** with the quit-hint and (in standalone) the no-daemon note.
- **Throughput** graph populates in **tunnel and proxy** mode and in **daemon and standalone**
  mode; the **latency sparkline is daemon-only** (omitted in standalone).
- Transient states and the other three tabs are visually intact (beyond gaining the footer and
  one fewer content row).
- Green `go build` + `go vet` + `go test ./... -race` + `golangci-lint` on **both** GOOS;
  `gofmt` clean; `go mod tidy` clean (only ntcharts added); `TestGermanComplete` green.
- No IPC/daemon protocol changes; no Linux/darwin behavior change outside the TUI.

## Non-goals / risks

- **Not** a full btop clone — a VPN's data is mostly static once connected; the liveliness is
  throughput + latency (flat graph when idle is expected).
- **Risk:** legibility regression from density — mitigated by keeping Tier 1 to two graph rows
  + two info panels and a compact fallback.
- **Risk:** terminal/braille compat — mitigated by the isolated wrapper (block-bar fallback)
  and manual cross-terminal check.
- **Risk:** new dependency surface — mitigated by pinning v0.5.2, govulncheck, and the wrapper.
