# Richer TUI — Tier 1 Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers-extended-cc:subagent-driven-development (if subagents available) or superpowers-extended-cc:executing-plans to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Turn the connected Status view of the pVPN TUI into a compact dashboard — live braille throughput graph, latency sparkline (daemon-only), reorganized info panels, and a persistent state-aware footer hotkey bar that also carries the "VPN stays up on Ctrl+C" / no-daemon hints.

**Architecture:** Enrich the Status tab in place (4-tab model kept). A pure rate-history ring buffer feeds an `ntcharts` chart wrapper (isolated behind two of our own functions). Throughput works in daemon and standalone mode (standalone via `rateFromDelta`); the latency sparkline is daemon-only. A new app-level footer is rendered below all authenticated views; its row is accounted for once in `contentHeight()`. No IPC/protocol changes; no behavior change outside the TUI.

**Tech Stack:** Go, Bubble Tea + Lip Gloss + bubbles (existing), `github.com/NimbleMarkets/ntcharts` v0.5.2 (new), `charmbracelet/x/ansi` (existing, for truncation).

**Spec:** `docs/superpowers/specs/2026-12-15-richer-tui-tier1-design.md` (review-approved).

**Conventions for every task:** TDD (write the failing test first where the task is testable). After each task, run the **task gate** and commit. End every commit message with:
```
Co-Authored-By: Claude Opus 4.8 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01DMyyaD5VKUT9a2RpJgYbd2
```

**Task gate (unless a task says otherwise):**
```bash
gofmt -l <changed .go files>                         # expect: (empty)
GOOS=darwin go build ./... && GOOS=linux go build ./...   # expect: no output
go vet ./...                                          # expect: no output
go test ./internal/tui/ -race -count=1               # expect: ok
GOOS=darwin ~/go/bin/golangci-lint run ./internal/tui/...   # expect: 0 issues
GOOS=linux  ~/go/bin/golangci-lint run ./internal/tui/...   # expect: 0 issues
```
If the task changed anything under `internal/i18n/` (locale TOML or `i18n_test.go`), ALSO run `go test ./internal/i18n/ -count=1` — it covers `TestNoUnusedKeys`, `TestNoUnknownKeys`, `TestGermanComplete`, and `TestStringsFit`, none of which run under the `./internal/tui/` gate. (These are the gates the plan review flagged as the ones most likely to bite.)

**Branch:** `feat/richer-tui-tier1` (already exists; holds the spec + plan + the `usage.md`/`todo.md` doc commits). After M4 (`feat/m4-port-forwarding`) merges to `main`, this branch is rebased onto `main` before its PR.

---

## File Structure

**New files:**
- `internal/tui/ratehist.go` + `ratehist_test.go` — rate-history ring buffer + `rateFromDelta` (pure).
- `internal/tui/chart.go` + `chart_test.go` — ntcharts wrapper: `renderThroughput`, `renderSparkline`.
- `internal/tui/footer.go` + `footer_test.go` — state-aware footer (`footerContext`, `footerHintKeys`, `renderFooter`).

**Modified files:**
- `internal/tui/app.go` — reserve `footerHeight`, subtract it in `contentHeight()`, render footer in `View()`, build `footerContext`.
- `internal/tui/status.go` — `hist`/`lastSampleAt` fields + push points; `SetDisconnected` clears; `SetSize` resizes; `State()` getter; remove per-card help lines; `viewConnected` dashboard redesign.
- `internal/tui/theme.go` — panel-title + series/sparkline styles.
- `internal/i18n/locales/{en,de,fr}.toml` — add `footer.*` keys; **delete** the now-unused `status.help_*` keys (Task 4).
- `internal/i18n/i18n_test.go` — add `footer` to the `keyRe` alternation (Task 3) so the footer keys count as "used".
- `go.mod` / `go.sum` — add ntcharts v0.5.2.
- `docs/usage.md`, `README.md` — footer/quit behavior + screenshot refresh.

**Task order (sequential; no parallel edits to shared files):** 1 → 2 → 3 → 4 → 5 → 6 → 7. Tasks 1–3 are independent/pure; 4–6 integrate and all touch `app.go`/`status.go`; 7 is docs.

---

### Task 1: ntcharts dependency + chart wrapper

**Files:**
- Create: `internal/tui/chart.go`, `internal/tui/chart_test.go`
- Modify: `go.mod`, `go.sum`

**Goal:** Isolate ntcharts behind two functions so the rest of the TUI never imports it directly.

- [ ] **Step 1: Add the dependency**

```bash
go get github.com/NimbleMarkets/ntcharts@v0.5.2
go mod tidy
```
Expected: `go.mod` gains the require; `go mod tidy` leaves the tree clean.

- [ ] **Step 2: Write the smoke test first** (`chart_test.go`)

```go
package tui

import (
	"strings"
	"testing"
)

func TestRenderThroughput_NonEmptyAndSafe(t *testing.T) {
	// Normal: two series produce a multi-line, non-empty chart.
	out := renderThroughput([]float64{1, 2, 3, 2, 1}, []float64{0, 1, 0, 1, 0}, 20, 4)
	if strings.TrimSpace(out) == "" {
		t.Fatal("expected non-empty chart output")
	}
	// Degenerate inputs must not panic or return garbage.
	_ = renderThroughput(nil, nil, 20, 4)
	_ = renderThroughput([]float64{5}, []float64{5}, 20, 4)
	_ = renderThroughput([]float64{1, 2}, []float64{1, 2}, 0, 0)
}

func TestRenderSparkline_WidthAndSafe(t *testing.T) {
	out := renderSparkline([]float64{1, 5, 2, 8, 3}, 10)
	if strings.TrimSpace(out) == "" {
		t.Fatal("expected non-empty sparkline")
	}
	_ = renderSparkline(nil, 10)
	_ = renderSparkline([]float64{3}, 10)
	_ = renderSparkline([]float64{1, 2, 3}, 0)
}
```

- [ ] **Step 3: Run it, expect FAIL** (`renderThroughput`/`renderSparkline` undefined)

```bash
go test ./internal/tui/ -run 'TestRender(Throughput|Sparkline)' 2>&1 | tail -5
```

- [ ] **Step 4: Implement `chart.go`** — confirm the exact v0.5.2 API first with `go doc github.com/NimbleMarkets/ntcharts/linechart/timeserieslinechart` and `go doc github.com/NimbleMarkets/ntcharts/sparkline`, then:

```go
package tui

// chart.go isolates github.com/NimbleMarkets/ntcharts. No other TUI file
// imports ntcharts, so a future swap (e.g. to hand-rolled bars) touches only
// this file. These functions are near pass-throughs; the unit-testable data
// shaping lives in ratehist.go, not here.

// renderThroughput draws a dual-series (download, upload) braille line chart
// sized w×h using ntcharts timeserieslinechart.DrawBraille. Empty/one-sample
// and non-positive sizes are handled without panicking (return "").
func renderThroughput(down, up []float64, w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	// Build a timeserieslinechart, push both series, DrawBraille, return View().
	// Confirm constructor + Push API against v0.5.2 go doc. Colour the series
	// with StyleDownload / StyleUpload (theme.go, added in Task 6) via the
	// chart's SetStyle/SetDataSetStyle if available; otherwise return raw and
	// colour at the call site.
	// ... ntcharts composition ...
}

// renderSparkline draws a single-series block-based (▁▂▃) sparkline of width w
// (height 1) using ntcharts sparkline.
func renderSparkline(vals []float64, w int) string {
	if w <= 0 || len(vals) == 0 {
		return ""
	}
	// ntcharts sparkline: new with width w, Push each value, Draw, return View().
}
```

Note: if coloring inside the chart proves awkward in v0.5.2, return the raw braille/blocks and apply `lipgloss` foreground at the call site in Task 6 — keep `chart.go` dependency-isolated regardless.

- [ ] **Step 5: Run tests, expect PASS**

```bash
go test ./internal/tui/ -run 'TestRender(Throughput|Sparkline)' -count=1
```

- [ ] **Step 6: Full task gate + dependency check**

```bash
go mod tidy && git diff --exit-code go.mod go.sum   # expect: no diff (tidy stable)
GOOS=darwin go build ./... && GOOS=linux go build ./...
GOOS=linux ~/go/bin/golangci-lint run ./internal/tui/...
```
(govulncheck is a CI-only check and is not installed locally — do not add it to the local gate.)

- [ ] **Step 7: Commit**

```bash
git add internal/tui/chart.go internal/tui/chart_test.go go.mod go.sum
git commit  # "feat(tui): ntcharts chart wrapper (throughput + sparkline) behind an isolated seam"
```

---

### Task 2: rate-history ring buffer + rateFromDelta (pure)

**Files:**
- Create: `internal/tui/ratehist.go`, `internal/tui/ratehist_test.go`

- [ ] **Step 1: Write the tests first** (`ratehist_test.go`)

```go
package tui

import (
	"testing"
	"time"
)

func TestRateHistory_PushEvictCap(t *testing.T) {
	h := newRateHistory(3)
	for i := 1; i <= 5; i++ {
		h.push(float64(i), float64(-i), float64(i*10))
	}
	rx, tx, lat := h.series()
	if got := []float64{3, 4, 5}; !eqF(rx, got) {
		t.Fatalf("rx=%v want %v", rx, got)
	}
	if got := []float64{-3, -4, -5}; !eqF(tx, got) {
		t.Fatalf("tx=%v want %v", tx, got)
	}
	if got := []float64{30, 40, 50}; !eqF(lat, got) {
		t.Fatalf("lat=%v want %v", lat, got)
	}
}

func TestRateHistory_ResizeShrinkKeepsNewest(t *testing.T) {
	h := newRateHistory(5)
	for i := 1; i <= 5; i++ {
		h.push(float64(i), 0, 0)
	}
	h.resize(2)
	rx, _, _ := h.series()
	if got := []float64{4, 5}; !eqF(rx, got) {
		t.Fatalf("after shrink rx=%v want %v", rx, got)
	}
	h.push(6, 0, 0)
	rx, _, _ = h.series()
	if got := []float64{5, 6}; !eqF(rx, got) {
		t.Fatalf("after push rx=%v want %v", rx, got)
	}
}

func TestRateHistory_ClearAndEmpty(t *testing.T) {
	h := newRateHistory(3)
	h.push(1, 2, 3)
	h.clear()
	if rx, _, _ := h.series(); len(rx) != 0 {
		t.Fatalf("clear left %v", rx)
	}
}

func TestRateFromDelta(t *testing.T) {
	// normal
	rx, tx := rateFromDelta(100, 10, 300, 30, 2*time.Second)
	if rx != 100 || tx != 10 {
		t.Fatalf("got rx=%v tx=%v want 100,10", rx, tx)
	}
	// first sample / zero dt -> 0
	if rx, tx := rateFromDelta(0, 0, 100, 100, 0); rx != 0 || tx != 0 {
		t.Fatalf("zero dt got %v,%v want 0,0", rx, tx)
	}
	// counter reset (non-monotonic) -> 0 for that series
	if rx, _ := rateFromDelta(500, 0, 100, 0, time.Second); rx != 0 {
		t.Fatalf("reset got rx=%v want 0", rx)
	}
}

func eqF(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
```

- [ ] **Step 2: Run, expect FAIL** (undefined `newRateHistory`, `rateFromDelta`)

```bash
go test ./internal/tui/ -run 'TestRate' 2>&1 | tail -5
```

- [ ] **Step 3: Implement `ratehist.go`**

```go
package tui

import "time"

// rateHistory is a fixed-capacity ring of recent throughput/latency samples,
// most-recent-last. Pure; the TUI's unit-testable graph shaping lives here.
type rateHistory struct {
	rx, tx, lat []float64
	capN        int
}

func newRateHistory(capN int) rateHistory {
	if capN < 1 {
		capN = 1
	}
	return rateHistory{capN: capN}
}

func (h *rateHistory) push(rx, tx, lat float64) {
	h.rx = appendCap(h.rx, rx, h.capN)
	h.tx = appendCap(h.tx, tx, h.capN)
	h.lat = appendCap(h.lat, lat, h.capN)
}

func (h *rateHistory) series() (rx, tx, lat []float64) { return h.rx, h.tx, h.lat }

func (h *rateHistory) clear() { h.rx, h.tx, h.lat = nil, nil, nil }

func (h *rateHistory) resize(capN int) {
	if capN < 1 {
		capN = 1
	}
	h.capN = capN
	h.rx = trimTail(h.rx, capN)
	h.tx = trimTail(h.tx, capN)
	h.lat = trimTail(h.lat, capN)
}

func appendCap(s []float64, v float64, capN int) []float64 {
	s = append(s, v)
	if len(s) > capN {
		s = s[len(s)-capN:]
	}
	return s
}

func trimTail(s []float64, capN int) []float64 {
	if len(s) > capN {
		return s[len(s)-capN:]
	}
	return s
}

// rateFromDelta computes bytes/sec from two byte-counter samples over real
// elapsed time dt. Returns 0 for the first sample (dt<=0) or a non-monotonic
// counter (a reset). Used only by standalone mode (the daemon supplies rates).
func rateFromDelta(prevRx, prevTx, nowRx, nowTx int64, dt time.Duration) (rxRate, txRate float64) {
	secs := dt.Seconds()
	if secs <= 0 {
		return 0, 0
	}
	if nowRx >= prevRx {
		rxRate = float64(nowRx-prevRx) / secs
	}
	if nowTx >= prevTx {
		txRate = float64(nowTx-prevTx) / secs
	}
	return rxRate, txRate
}
```

- [ ] **Step 4: Run, expect PASS**

```bash
go test ./internal/tui/ -run 'TestRate' -race -count=1
```

- [ ] **Step 5: Task gate + commit**

```bash
git add internal/tui/ratehist.go internal/tui/ratehist_test.go
git commit  # "feat(tui): rate-history ring buffer + rateFromDelta (pure)"
```

---

### Task 3: state-aware footer + i18n keys

**Files:**
- Create: `internal/tui/footer.go`, `internal/tui/footer_test.go`
- Modify: `internal/i18n/locales/en.toml`, `de.toml`, `fr.toml`, and `internal/i18n/i18n_test.go`

**Goal:** A footer whose *key selection* is pure/testable and independent of language; translation+truncation happens in `renderFooter`.

- [ ] **Step 1: Add i18n keys first — under the existing `[strings]` table.** The locales use a **single `[strings]` table with quoted, dotted keys** (decoded into `catalog.Strings`); a separate `[footer]` table would be silently ignored by the decoder. Add under the existing `[strings]` table in `en.toml`:

```toml
"footer.close_ui" = "Ctrl+C close UI (VPN stays up)"
"footer.quit_standalone" = "Ctrl+C disconnect & quit"
"footer.disconnect" = "d disconnect"
"footer.back" = "d back"
"footer.refresh" = "r refresh"
"footer.standalone_note" = "standalone — run pvpnd for background VPN"
```

Add the **same keys** to `de.toml` (required — `TestGermanComplete` + `TestNoUnknownKeys` enforce de ⊇ en) and `fr.toml` (best-effort), under their `[strings]` tables. Suggested de:
```toml
"footer.close_ui" = "Strg+C schließt UI (VPN bleibt aktiv)"
"footer.quit_standalone" = "Strg+C trennen & beenden"
"footer.disconnect" = "d trennen"
"footer.back" = "d zurück"
"footer.refresh" = "r aktualisieren"
"footer.standalone_note" = "eigenständig — pvpnd für Hintergrund-VPN starten"
```

Then edit `internal/i18n/i18n_test.go`: add `footer` to the `keyRe` alternation (~line 32) so it reads `(?:nav|app|login|status|servers|settings|footer)\.…`. Without this, `TestNoUnusedKeys` never collects the `footer.*` literals (used in `footer.go`, Step 4) as referenced, and every footer key fails as "not used".

- [ ] **Step 2: Write the test first** (`footer_test.go`) — assert KEY selection, language-independent:

```go
package tui

import (
	"slices"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func TestFooterHintKeys(t *testing.T) {
	cases := []struct {
		name string
		ctx  footerContext
		want []string
	}{
		{"connected daemon", footerContext{view: ViewStatus, statusState: "connected", daemonMode: true},
			[]string{"footer.close_ui", "footer.disconnect", "footer.refresh"}},
		{"error daemon", footerContext{view: ViewStatus, statusState: "error", daemonMode: true},
			[]string{"footer.close_ui", "footer.back"}},
		{"reconnecting daemon", footerContext{view: ViewStatus, statusState: "reconnecting", daemonMode: true},
			[]string{"footer.close_ui", "footer.disconnect"}},
		{"servers daemon", footerContext{view: ViewServers, daemonMode: true},
			[]string{"footer.close_ui"}},
		{"connected standalone", footerContext{view: ViewStatus, statusState: "connected", daemonMode: false},
			[]string{"footer.quit_standalone", "footer.disconnect", "footer.refresh", "footer.standalone_note"}},
	}
	for _, c := range cases {
		if got := footerHintKeys(c.ctx); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestRenderFooter_TruncatesToWidth(t *testing.T) {
	out := renderFooter(10, footerContext{view: ViewStatus, statusState: "connected", daemonMode: true})
	if w := lipgloss.Width(out); w > 10 {
		t.Fatalf("footer width %d > 10", w)
	}
}
```

- [ ] **Step 3: Run, expect FAIL**

```bash
go test ./internal/tui/ -run 'TestFooter|TestRenderFooter' 2>&1 | tail -5
```

- [ ] **Step 4: Implement `footer.go`**

```go
package tui

import (
	"strings"

	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/charmbracelet/x/ansi"
)

type footerContext struct {
	view        View
	statusState string // StatusModel state when view == ViewStatus
	daemonMode  bool
}

// footerHintKeys returns the i18n keys for the context, in display order.
// Pure and language-independent so it is unit-tested directly.
func footerHintKeys(ctx footerContext) []string {
	var keys []string
	if ctx.daemonMode {
		keys = append(keys, "footer.close_ui")
	} else {
		keys = append(keys, "footer.quit_standalone")
	}
	if ctx.view == ViewStatus {
		switch ctx.statusState {
		case "connected":
			keys = append(keys, "footer.disconnect", "footer.refresh")
		case "error", "disconnected":
			keys = append(keys, "footer.back")
		case "reconnecting":
			keys = append(keys, "footer.disconnect")
		}
	}
	if !ctx.daemonMode {
		keys = append(keys, "footer.standalone_note")
	}
	return keys
}

func renderFooter(w int, ctx footerContext) string {
	if w <= 0 {
		return ""
	}
	keys := footerHintKeys(ctx)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = i18n.T(k)
	}
	line := strings.Join(parts, " · ")
	line = ansi.Truncate(line, w, "")
	return StyleHelp.Render(line)
}
```

- [ ] **Step 5: Run, expect PASS; verify the FULL i18n suite**

```bash
go test ./internal/tui/ -run 'TestFooter|TestRenderFooter' -count=1
go test ./internal/i18n/ -count=1   # full: TestNoUnusedKeys + TestNoUnknownKeys + TestGermanComplete + TestStringsFit
```

- [ ] **Step 6: Task gate + commit**

```bash
git add internal/tui/footer.go internal/tui/footer_test.go internal/i18n/locales/ internal/i18n/i18n_test.go
git commit  # "feat(tui): state-aware footer hotkey bar + i18n keys"
```

---

### Task 4: wire footer into app.go; height accounting; remove per-card Status help

**Files:**
- Modify: `internal/tui/app.go`, `internal/tui/status.go`, `internal/i18n/locales/{en,de,fr}.toml`

- [ ] **Step 1: Add a `State()` getter to StatusModel** (`status.go`) so `app.go` can build `footerContext`:

```go
// State reports the StatusModel's current state string (connected, error, ...).
func (m StatusModel) State() string { return m.state }
```

- [ ] **Step 2: Height accounting in `app.go`.** Add `const footerHeight = 1` next to `navHeight`. Change `contentHeight()`:

```go
func (a App) contentHeight() int {
	return a.height - navHeight - footerHeight
}
```

- [ ] **Step 3: Render the footer in `App.View()`.** For authenticated, non-login/non-loading screens, append the footer below the content (nav + content + footer):

```go
if a.authenticated && a.view != ViewLogin && a.view != ViewLoading {
	nav := a.renderNav("")
	foot := renderFooter(a.width, footerContext{
		view:        a.view,
		statusState: a.status.State(),
		daemonMode:  a.daemonMode,
	})
	return lipgloss.JoinVertical(lipgloss.Left, nav, content, foot)
}
```
Leave the login/loading branch (which returns `content`) unchanged.

- [ ] **Step 4: Remove the per-card help lines AND delete their i18n keys** (`status.go` + all three locales). Drop the trailing `StyleHelp.Render(i18n.T("status.help_*"))` rows from `viewConnected` (status.go:405), `viewError` (416), `viewReconnecting` (432), `viewDisconnected` (451) — the footer now carries the hints. **This makes `status.help_connected` / `help_error` / `help_reconnecting` / `help_disconnected` unused, which FAILS `TestNoUnusedKeys`** — so you MUST also delete those four keys from `en.toml`, `de.toml`, AND `fr.toml` together (`TestNoUnknownKeys` forbids a de/fr key missing from en, so they must go in lockstep). Leave the rest of each card intact. (Any stale `fitLimits` entries for those keys in i18n_test.go are harmless — `TestStringsFit` skips absent keys — but remove them if present for tidiness.)

- [ ] **Step 5: Add a focused test** for the height math (new `internal/tui/layout_test.go`):

```go
package tui

import "testing"

func TestContentHeightReservesNavAndFooter(t *testing.T) {
	a := App{height: 40}
	if got, want := a.contentHeight(), 40-navHeight-footerHeight; got != want {
		t.Fatalf("contentHeight=%d want %d", got, want)
	}
}
```

- [ ] **Step 6: Run + build**

```bash
go test ./internal/tui/ -race -count=1
go test ./internal/i18n/ -count=1   # TestNoUnusedKeys/TestNoUnknownKeys after deleting status.help_* keys
GOOS=darwin go build ./... && GOOS=linux go build ./...
```
Expected: green. (Visual confirmation that the footer shows and nothing overflows is in the manual checklist.)

- [ ] **Step 7: Task gate + commit**

```bash
git add internal/tui/app.go internal/tui/status.go internal/tui/layout_test.go internal/i18n/locales/
git commit  # "feat(tui): render footer on all tabs; reserve its row; consolidate Status hints"
```

---

### Task 5: integrate rate-history into StatusModel

**Files:**
- Modify: `internal/tui/status.go`

- [ ] **Step 1: Add fields** to `StatusModel`: `hist rateHistory`, `lastSampleAt time.Time`, `lastRx, lastTx int64` (previous byte counters for the standalone delta). Initialize `hist` in `NewStatusModel` (`newRateHistory(defaultHistCap)` with a const like `defaultHistCap = 120`). Note `m.rxRate`/`m.txRate` already exist as **int64** fields (status.go:38-40).

- [ ] **Step 2: Clear on disconnect.** In `SetDisconnected`, add `m.hist.clear()` and reset `lastSampleAt`/`lastRx`/`lastTx` to zero.

- [ ] **Step 3: Resize on size change.** In `SetSize`, compute the throughput panel inner width (a small helper `throughputInnerWidth(w)` = content width minus box borders) and call `m.hist.resize(innerWidth)`.

- [ ] **Step 4: Push points (the review-critical part).**
  - **Daemon:** in `StatusModel.UpdateDaemon`, in the `daemonStatsMsg` handler (status.go ~224-242, right after `SetDaemonRates` applies fresh poll values — confirmed those fields are populated there), push one sample: `m.hist.push(float64(m.rxRate), float64(m.txRate), float64(m.latencyMS))`. Do **not** push on the generic `tickMsg` in daemon mode.
  - **Standalone:** in `StatusModel.Update`, in the `tickMsg` connected branch (status.go ~284-296). `conn.Stats()` sets `m.stats` **only on success**, so **nil-guard**: skip sampling when `m.stats == nil`. Otherwise `dt := now.Sub(m.lastSampleAt)` (first sample — `lastSampleAt` zero — pushes 0,0 via `rateFromDelta`), then `rx, tx := rateFromDelta(m.lastRx, m.lastTx, m.stats.RxBytes, m.stats.TxBytes, dt)`, store `m.rxRate = int64(rx); m.txRate = int64(tx)` (**explicit int64 cast** — the fields are int64, `rateFromDelta` returns float64), update `m.lastRx/m.lastTx/m.lastSampleAt`, and `m.hist.push(rx, tx, 0)` (latency stays 0 — daemon-only).

- [ ] **Step 5: Test the pure record helper.** Extract the standalone sampling into a pure helper to test it:

```go
// sampleStandalone computes this interval's rates from the previous counters
// over real elapsed time; returns the rates to push (and to store as int64).
func sampleStandalone(prevRx, prevTx, nowRx, nowTx int64, prevAt, now time.Time) (rx, tx float64) {
	return rateFromDelta(prevRx, prevTx, nowRx, nowTx, now.Sub(prevAt))
}
```
```go
func TestSampleStandalone(t *testing.T) {
	t0 := time.Unix(1000, 0)
	rx, tx := sampleStandalone(0, 0, 2000, 400, t0, t0.Add(2*time.Second))
	if rx != 1000 || tx != 200 {
		t.Fatalf("got %v,%v want 1000,200", rx, tx)
	}
}
```

- [ ] **Step 6: Run + gate + commit**

```bash
go test ./internal/tui/ -race -count=1
git add internal/tui/status.go internal/tui/*_test.go
git commit  # "feat(tui): feed the rate-history buffer (daemon poll + standalone delta)"
```

---

### Task 6: theme additions + connected dashboard render

**Files:**
- Modify: `internal/tui/theme.go`, `internal/tui/status.go`
- Create (optional): `internal/tui/dashboard.go` (if `viewConnected` gets large)
- Modify: `internal/i18n/locales/{en,de,fr}.toml` (panel titles + "waiting for traffic")

**Goal:** Replace the flat `viewConnected` card with the dashboard: header strip + throughput panel + two-column connection/live panels, with a compact fallback.

- [ ] **Step 1: Theme** (`theme.go`): add `StylePanelTitle`, `StyleDownload`, `StyleUpload`, `StyleSparkline` (reuse existing `ColorPrimary`/`ColorAccent`/`ColorFgDim` where possible; add at most 1–2 new color constants).

- [ ] **Step 2: i18n** — add `status.panel_throughput`, `status.panel_connection`, `status.panel_live`, `status.waiting_traffic` to en+de (+fr best-effort), under the `[strings]` tables. (These use the existing `status` branch of `keyRe`, so no test-regex change is needed.)

- [ ] **Step 3: Write the fallback-threshold test first** (pure):

```go
func TestUseCompactStatus(t *testing.T) {
	if !useCompactStatus(50, 20) { // too narrow
		t.Fatal("want compact at width 50")
	}
	if useCompactStatus(100, 30) {
		t.Fatal("want full dashboard at 100x30")
	}
}
```

- [ ] **Step 4: Implement the layout decision + dashboard.**
  - `useCompactStatus(w, h int) bool` — true below a width/height threshold (e.g. `w < 60 || h < 12`); unit-tested.
  - `viewConnected`: if `useCompactStatus(m.width, m.height)` → render the existing compact card (keep the old body as `viewConnectedCompact`). Else compose:
    - **Header strip** box: state badge + server + `entry→exit` route + duration (+ clock).
    - **Throughput panel** box: `↓/↑` current-rate labels + `renderThroughput(rxSeries, txSeries, innerW, 2)`; when no data yet, show the dim `status.waiting_traffic` label.
    - **Connection + live** boxes joined with `lipgloss.JoinHorizontal`: connection (Server IP, Protocol, Mode, Kill switch — or proxy addresses + "kill switch n/a" in proxy mode); live (Latency + `renderSparkline(latSeries, w)` **daemon only**, Exit IP, Totals ↓/↑, Port fwd + relay hint, proxy-active in proxy mode).
  - Reuse `kvRow`, `formatBytes`, `formatDuration`, `countryFlag`, existing styles. Place within `m.height-1` (unchanged); the footer row is handled in `app.go`.

- [ ] **Step 5: Run + gate**

```bash
go test ./internal/tui/ -race -count=1
go test ./internal/i18n/ -count=1   # full i18n suite (unused/unknown/parity/fit)
GOOS=darwin go build ./... && GOOS=linux go build ./...
GOOS=linux ~/go/bin/golangci-lint run ./internal/tui/...
```

- [ ] **Step 6: Commit**

```bash
git add internal/tui/theme.go internal/tui/status.go internal/tui/dashboard.go internal/i18n/locales/ internal/tui/*_test.go
git commit  # "feat(tui): connected Status dashboard — throughput graph, latency sparkline, panels"
```

---

### Task 7: docs + screenshot

**Files:**
- Modify: `docs/usage.md`, `README.md`
- Modify (maybe): `assets/tui-grid.png` (and others) via the screenshot tool

- [ ] **Step 1: Docs.** In `docs/usage.md` ("Launching the TUI") and `README.md`, note the new footer, the live throughput graph / latency sparkline on the Status view, and that the footer makes the "Ctrl+C closes UI, VPN stays up" behavior explicit. Update the Keybindings table if needed.

- [ ] **Step 2: Screenshot.** If `tools/screenshot` can regenerate `assets/tui-*.png` headlessly, refresh the Status image to show the dashboard; otherwise leave a note that Patrick regenerates it on a real terminal (needs a live connection for the populated graph).

- [ ] **Step 3: Doc-only gate + commit**

```bash
GOOS=darwin go build ./... && GOOS=linux go build ./...   # sanity (screenshot tool may build)
git add docs/usage.md README.md assets/ 2>/dev/null
git commit  # "docs(tui): document the Status dashboard + footer; refresh screenshot"
```

---

## After all tasks

- [ ] **Whole-branch review** (subagent-driven final reviewer): verify the spec's success criteria, both-GOOS build/vet/test(-race)/lint, `gofmt`, `go mod tidy` clean (only ntcharts added), the FULL i18n suite green (`TestNoUnusedKeys`/`TestNoUnknownKeys`/`TestGermanComplete`/`TestStringsFit`), no IPC/protocol change, transient states + other tabs intact.
- [ ] **Full gate from the repo root:**

```bash
gofmt -l $(git diff --name-only main -- '*.go')
GOOS=darwin go build ./... && GOOS=linux go build ./...
go vet ./...
go test ./... -race -count=1
GOOS=darwin ~/go/bin/golangci-lint run ./... ; GOOS=linux ~/go/bin/golangci-lint run ./...
go mod tidy && git diff --exit-code go.mod go.sum
```

- [ ] **Manual (owed to Patrick), both iTerm2 + a Linux terminal:** throughput graph updates live (daemon + standalone), latency sparkline moves (daemon only), panels reflow on resize, compact fallback at small sizes, proxy-mode variant, footer hints correct per state (connected vs reconnecting vs error = disconnect vs disconnect vs back), standalone "run pvpnd" note, braille renders; eyeball Servers / Settings / Profiles since `contentHeight()` shrank by one row.

- [ ] Then: superpowers-extended-cc:finishing-a-development-branch (rebase onto `main` once M4 is merged; open PR; merge on green CI).
