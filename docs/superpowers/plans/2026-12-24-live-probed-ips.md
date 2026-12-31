# Live-Probed IPs in the Status Panel — Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers-extended-cc:subagent-driven-development (if
> subagents available) or superpowers-extended-cc:executing-plans to implement this plan. Steps
> use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the misleading listed "Exit IP" row in the connected Status panel with two
live-probed rows — **VPN IP** (observed egress) and **Your IP** (real address) — sourced from
Proton's own `/vpn/v1/location`, probed async and mode-aware.

**Architecture:** An `api.Client.GetLocationVia` seam dials the (pinned) Proton API host through
an alternate dialer via a context override, reusing all auth/retry/app-version logic. The daemon
probes IPs async (pre-connect capture + post-connect probe + 60s self-heal), stores results under
`d.mu` like `latencyMS`, and surfaces them through new `StatusData` fields. The TUI renders two
rows with `checking…` / `—` / value states and a `(before connect)` marker in tunnel mode.

**Tech Stack:** Go; wireguard-go gVisor netstack (`conn.LatencyNet()`); Bubble Tea / Lip Gloss
TUI; TOML i18n (en/de/fr).

**Spec:** `docs/superpowers/specs/2026-12-24-live-probed-ips-design.md` (approved).

**Branch:** `feat/tui-live-ips` (already created; spec committed).

---

## File Structure

| File | Responsibility | Change |
|------|----------------|--------|
| `internal/api/client.go` | API client + transport | Factor `pinnedDial`; ctx dial override; `GetLocationVia` |
| `internal/api/location_via_test.go` | API seam tests | **new** |
| `internal/ipc/protocol.go` | IPC wire types | Add 4 `StatusData` fields |
| `internal/ipc/protocol_test.go` | IPC tests | Add round-trip asserts |
| `internal/daemon/daemon.go` | daemon state + probes | State, helpers, reset, pre-connect capture, probe loop, `fillLiveStats` |
| `internal/daemon/daemon_ipprobe_test.go` | daemon probe tests | **new** |
| `internal/tui/status.go` | TUI model + full view | Model fields, copy-through, `ipRowValue`, `statsRows`, `statusLabelKeys` |
| `internal/tui/dashboard.go` | TUI dashboard panel | `dashLiveContent` two IP rows |
| `internal/tui/status_livestats_test.go` | TUI live-stats tests | Update for new rows |
| `internal/tui/dashboard_test.go` | TUI dashboard tests | Update for new rows |
| `internal/i18n/locales/{en,de,fr}.toml` | i18n catalogs | Retire `status.exit_ip`; add 4 keys |

**Kept unchanged:** `internal/vpn/connection.go` (read-only use of `LatencyNet()`); `exit_ip`
stays in `StatusData` for back-compat (just unrendered); `cmd/pvpnctl` output.

---

## Task 1: API seam — `GetLocationVia`

**Files:**
- Modify: `internal/api/client.go`
- Test: `internal/api/location_via_test.go` (create)

The probe for the VPN IP (proxy mode) must send `GetLocation` through the tunnel's netstack while
preserving the client's pinned-host rewrite, headers, auth, retry, and app-version healing. Do
this by (a) factoring the inline pinned-dial closure into a reusable method, and (b) letting a
single call carry an alternate dialer via `context`, so the whole `doRequest` path is reused.

- [ ] **Step 1: Write the failing test** `internal/api/location_via_test.go`

```go
package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// GetLocationVia must route the request through the supplied dialer, and that
// dialer must receive the client's *pinned* ip:port (rewrite applied), not the
// original hostname. The response IP must round-trip.
func TestGetLocationViaUsesDialerAndPinning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(LocationResponse{Code: 1000, IP: "185.98.169.79"})
	}))
	defer srv.Close()
	srvHost, srvPort, _ := net.SplitHostPort(srv.Listener.Addr().String())

	c := NewClient(nil)
	// Point the API host's pinned IP at the test server and make baseURL use that host.
	c.baseURL = "http://api.test.invalid:" + srvPort
	c.SetPinnedHosts(map[string][]string{"api.test.invalid": {srvHost}})

	var gotAddr string
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		gotAddr = addr // must be the pinned ip:port
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}

	loc, err := c.GetLocationVia(context.Background(), dial)
	if err != nil {
		t.Fatalf("GetLocationVia: %v", err)
	}
	if loc.IP != "185.98.169.79" {
		t.Errorf("IP = %q, want 185.98.169.79", loc.IP)
	}
	wantAddr := net.JoinHostPort(srvHost, srvPort)
	if gotAddr != wantAddr {
		t.Errorf("dialer saw %q, want pinned %q", gotAddr, wantAddr)
	}
}

// GetLocation (default transport) must still work unchanged.
func TestGetLocationDefaultTransportUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(LocationResponse{Code: 1000, IP: "203.0.113.5"})
	}))
	defer srv.Close()

	c := NewClient(nil)
	c.baseURL = srv.URL
	loc, err := c.GetLocation(context.Background())
	if err != nil || loc.IP != "203.0.113.5" {
		t.Fatalf("GetLocation = %+v, err=%v", loc, err)
	}
}
```

> Note: if `SetPinnedHosts` does not already exist, add a small exported setter (or set
> `c.pinnedHosts` via an existing method — check `client.go`). The pinned map field is
> `c.pinnedHosts`; reuse whatever setter the daemon already uses to pin API IPs.

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./internal/api/ -run 'TestGetLocationVia|TestGetLocationDefaultTransport' -v`
Expected: FAIL — `GetLocationVia` undefined.

- [ ] **Step 3: Factor the pinned-dial rewrite** in `internal/api/client.go`

Add a method (place near `NewClient`):

```go
// pinnedDial wraps a base dial func with the client's pinned-host rewrite: when
// the host has pinned IPs, each is tried in order as ip:port; otherwise base is
// called with the original address. Shared by the default transport and by
// per-call dialer overrides (GetLocationVia) so the rewrite lives in one place.
func (c *Client) pinnedDial(base func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return base(ctx, network, addr)
		}
		c.mu.RLock()
		ips := c.pinnedHosts[host]
		c.mu.RUnlock()
		if len(ips) == 0 {
			return base(ctx, network, addr)
		}
		var lastErr error
		for _, ip := range ips {
			conn, err := base(ctx, network, net.JoinHostPort(ip, port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		return nil, fmt.Errorf("all pinned IPs for %s unreachable: %w", host, lastErr)
	}
}
```

Then in `NewClient`, replace the inline `DialContext: func(...) {...}` closure (the whole
transport block, `client.go:105-133`) with:

```go
	c.transport = &http.Transport{
		DialContext:           c.pinnedDial(dialer.DialContext),
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
	}
```

- [ ] **Step 4: Add the context dial override** in `internal/api/client.go`

```go
type dialOverrideKey struct{}

// withDialOverride returns a context that makes the next doRequest dial through
// dial (with the pinned-host rewrite still applied) instead of the default
// transport. Scoped to the call, so it is concurrency-safe on a shared Client.
func withDialOverride(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error)) context.Context {
	return context.WithValue(ctx, dialOverrideKey{}, dial)
}

func dialOverrideFrom(ctx context.Context) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d, _ := ctx.Value(dialOverrideKey{}).(func(ctx context.Context, network, addr string) (net.Conn, error))
	return d
}
```

In `doSingleRequestOnce`, replace `resp, err := c.httpClient.Do(req)` (`client.go:519`) with:

```go
	client := c.httpClient
	if dial := dialOverrideFrom(ctx); dial != nil {
		// One-shot client dialing through the override. DisableKeepAlives so
		// no pooled connection on the tunnel lingers past the probe.
		oneShot := &http.Client{
			Timeout: DefaultTimeout,
			Transport: &http.Transport{
				DialContext:           c.pinnedDial(dial),
				DisableKeepAlives:     true,
				TLSHandshakeTimeout:   10 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
				ForceAttemptHTTP2:     true,
			},
		}
		defer oneShot.CloseIdleConnections()
		client = oneShot
	}
	resp, err := client.Do(req)
```

- [ ] **Step 5: Add `GetLocationVia`** in `internal/api/client.go` (next to `GetLocation`)

```go
// GetLocationVia runs GetLocation but dials the (pinned) Proton API host through
// dial instead of the default transport — used to observe the VPN egress IP by
// sending the location request through the tunnel's netstack. All auth, retry,
// rate-limit and app-version handling is shared with GetLocation.
func (c *Client) GetLocationVia(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error)) (*LocationResponse, error) {
	return c.GetLocation(withDialOverride(ctx, dial))
}
```

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test ./internal/api/ -race -run 'TestGetLocationVia|TestGetLocationDefaultTransport' -v`
Expected: PASS (both).

- [ ] **Step 7: Full api package + gofmt/vet**

Run: `gofmt -l internal/api/ && go vet ./internal/api/ && go test ./internal/api/ -race`
Expected: no gofmt output; vet clean; all tests pass.

- [ ] **Step 8: Commit**

```bash
git add internal/api/
git commit -m "feat(api): add GetLocationVia to probe location through an alternate dialer"
```

---

## Task 2: IPC `StatusData` fields

**Files:**
- Modify: `internal/ipc/protocol.go`
- Test: `internal/ipc/protocol_test.go`

- [ ] **Step 1: Write the failing test** — add to `internal/ipc/protocol_test.go`

```go
func TestStatusDataIPFieldsRoundTrip(t *testing.T) {
	sd := StatusData{
		State: "connected", YourIP: "72.14.201.205", VPNIP: "185.98.169.79",
		YourIPPreConnect: true, IPProbing: true,
	}
	b, err := json.Marshal(sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"your_ip"`, `"vpn_ip"`, `"your_ip_pre_connect"`, `"ip_probing"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("marshaled StatusData missing %s: %s", key, b)
		}
	}
	var out StatusData
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.YourIP != sd.YourIP || out.VPNIP != sd.VPNIP ||
		!out.YourIPPreConnect || !out.IPProbing {
		t.Errorf("round-trip mismatch: %+v", out)
	}
}
```

> `internal/ipc/protocol_test.go` does not yet import `"strings"` (it imports `bufio`, `bytes`,
> `encoding/json`, `testing`). Add `"strings"` to the import block.

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/ipc/ -run TestStatusDataIPFields -v` → FAIL (unknown fields).

- [ ] **Step 3: Add the fields** to `StatusData` in `internal/ipc/protocol.go` (after `ExitIP`,
  `protocol.go:82`)

```go
	// Live-probed IPs (observed via Proton /vpn/v1/location). All optional.
	YourIP           string `json:"your_ip,omitempty"`             // real IP (direct path, or pre-connect capture in tunnel mode)
	VPNIP            string `json:"vpn_ip,omitempty"`              // observed VPN egress IP
	YourIPPreConnect bool   `json:"your_ip_pre_connect,omitempty"` // YourIP was captured before connect (tunnel mode)
	IPProbing        bool   `json:"ip_probing,omitempty"`          // an initial IP probe is in flight ("checking…")
```

- [ ] **Step 4: Run to verify it passes**

Run: `go test ./internal/ipc/ -race` → PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/ipc/
git commit -m "feat(ipc): add your_ip/vpn_ip/pre-connect/probing fields to StatusData"
```

---

## Task 3: Daemon probe state, helpers, reset, pre-connect capture, `fillLiveStats`

**Files:**
- Modify: `internal/daemon/daemon.go`
- Test: `internal/daemon/daemon_ipprobe_test.go` (create)

- [ ] **Step 1: Add state, consts, and injectable seam** to `internal/daemon/daemon.go`

In the `Daemon` struct, after `latencyMS int64` (`daemon.go:79`):

```go
	// Live-probed IPs (guarded by mu). yourIP is the real address (direct
	// path, or the pre-connect capture in tunnel mode); vpnIP is the observed
	// egress. yourIPPreConnect marks yourIP as a pre-connect snapshot.
	// ipProbing is true from connect until the first probe returns (drives
	// the "checking…" state). All reset at the top of doConnect.
	yourIP           string
	vpnIP            string
	yourIPPreConnect bool
	ipProbing        bool

	// Test seams: when non-nil, used instead of the real Proton location
	// probes so unit tests never hit the network.
	locate    func(ctx context.Context) (string, error)                       // direct GetLocation → IP
	locateVia func(ctx context.Context, conn *vpn.Connection) (string, error) // netstack GetLocationVia → IP
```

Add consts near `latencyProbeInterval` (`daemon.go:1319`):

```go
const (
	ipProbeInterval     = 60 * time.Second // self-heal re-probe cadence
	ipProbeTimeout      = 5 * time.Second  // per location call
	ipPreConnectTimeout = 3 * time.Second  // best-effort real-IP capture before kill switch
)
```

Add the seam helpers (production falls back to the real client when the func is nil):

```go
// locateIP returns the IP Proton observes over the daemon's default (host) path.
func (d *Daemon) locateIP(ctx context.Context) (string, error) {
	if d.locate != nil {
		return d.locate(ctx)
	}
	loc, err := d.client.GetLocation(ctx)
	if err != nil {
		return "", err
	}
	return loc.IP, nil
}

// locateIPVia returns the IP Proton observes for a location request dialed
// through conn's tunnel netstack (proxy-mode VPN-IP probe).
func (d *Daemon) locateIPVia(ctx context.Context, conn *vpn.Connection) (string, error) {
	if d.locateVia != nil {
		return d.locateVia(ctx, conn)
	}
	n := conn.LatencyNet()
	if n == nil {
		return "", fmt.Errorf("no netstack handle for VPN-IP probe")
	}
	loc, err := d.client.GetLocationVia(ctx, n.DialContext)
	if err != nil {
		return "", err
	}
	return loc.IP, nil
}
```

- [ ] **Step 2: Reset IP state in `doConnect`** — in the reset block (`daemon.go:868-869`, where
  `d.rates.Reset(); d.latencyMS = 0` sit, inside `d.mu.Lock()`/`Unlock()` at 870), add:

```go
	d.rates.Reset()
	d.latencyMS = 0
	d.yourIP = ""
	d.vpnIP = ""
	d.yourIPPreConnect = false
	d.ipProbing = true // first probe will clear this
```

- [ ] **Step 3: Add the pre-connect capture** and kick it right after the reset block's
  `d.mu.Unlock()` (`daemon.go:869`), **after** the reset so it is not wiped:

```go
	// Capture the real IP now, before any kill switch seals the direct path,
	// so tunnel mode can still show "Your IP". Best-effort and concurrent;
	// connect never blocks on it. In proxy mode the post-connect live probe
	// supersedes this with a live reading.
	go d.captureYourIPPreConnect()
```

Add the method:

```go
// captureYourIPPreConnect records the real IP before connect (tunnel mode's only
// chance, since its kill switch later blocks the direct path). Only sets yourIP
// while it is still empty, so it never clobbers a live proxy-mode reading.
func (d *Daemon) captureYourIPPreConnect() {
	ctx, cancel := context.WithTimeout(d.ctx, ipPreConnectTimeout)
	defer cancel()
	ip, err := d.locateIP(ctx)
	if err != nil || ip == "" {
		return
	}
	d.mu.Lock()
	if d.yourIP == "" {
		d.yourIP = ip
		d.yourIPPreConnect = true
	}
	d.mu.Unlock()
}
```

- [ ] **Step 4: Populate the fields in `fillLiveStats`** (`daemon.go:608`). Extend the existing
  `d.mu.RLock()` read block and assignments:

```go
func (d *Daemon) fillLiveStats(data *ipc.StatusData, exitIP string, proxyActive int) {
	d.mu.RLock()
	rx, tx := d.rates.Rates()
	lat := d.latencyMS
	yourIP := d.yourIP
	vpnIP := d.vpnIP
	preConnect := d.yourIPPreConnect
	probing := d.ipProbing
	d.mu.RUnlock()

	data.RxRate = rx
	data.TxRate = tx
	data.LatencyMS = lat
	data.ExitIP = exitIP // kept for back-compat; no longer rendered
	data.YourIP = yourIP
	data.VPNIP = vpnIP
	data.YourIPPreConnect = preConnect
	data.IPProbing = probing
	if data.Mode == "proxy" {
		data.ProxyActive = proxyActive
	}
}
```

- [ ] **Step 5: Write tests** `internal/daemon/daemon_ipprobe_test.go`

```go
package daemon

import (
	"context"
	"testing"

	"github.com/YourDoritos/pvpn/internal/ipc"
)

// fillLiveStats surfaces the cached probe fields.
func TestFillLiveStatsSurfacesIPs(t *testing.T) {
	d := &Daemon{}
	d.yourIP = "72.14.201.205"
	d.vpnIP = "185.98.169.79"
	d.yourIPPreConnect = true
	d.ipProbing = true

	var data ipc.StatusData
	data.Mode = "tunnel"
	d.fillLiveStats(&data, "79.127.185.164", 0)

	if data.YourIP != "72.14.201.205" || data.VPNIP != "185.98.169.79" {
		t.Errorf("IPs not surfaced: %+v", data)
	}
	if !data.YourIPPreConnect || !data.IPProbing {
		t.Errorf("flags not surfaced: %+v", data)
	}
	if data.ExitIP != "79.127.185.164" {
		t.Errorf("exit IP (back-compat) dropped: %+v", data)
	}
}

// Pre-connect capture records the real IP and marks it pre-connect.
func TestCaptureYourIPPreConnect(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil }
	d.captureYourIPPreConnect()
	if d.yourIP != "72.14.201.205" || !d.yourIPPreConnect {
		t.Errorf("pre-connect capture = %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// A failing capture leaves yourIP empty.
func TestCaptureYourIPPreConnectFailureLeavesEmpty(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.locate = func(ctx context.Context) (string, error) { return "", context.DeadlineExceeded }
	d.captureYourIPPreConnect()
	if d.yourIP != "" || d.yourIPPreConnect {
		t.Errorf("expected empty, got %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// Capture must not clobber an already-set (live) yourIP.
func TestCaptureYourIPPreConnectDoesNotClobber(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.yourIP = "live.value"
	d.locate = func(ctx context.Context) (string, error) { return "stale.value", nil }
	d.captureYourIPPreConnect()
	if d.yourIP != "live.value" || d.yourIPPreConnect {
		t.Errorf("clobbered live value: %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}
```

> If constructing `&Daemon{}` directly is insufficient (e.g. nil maps panic in other paths),
> mirror the construction style already used in `internal/daemon/daemon_profile_test.go`.

- [ ] **Step 6: Run tests + gates**

Run: `gofmt -l internal/daemon/ && go vet ./internal/daemon/ && go test ./internal/daemon/ -race -run 'TestFillLiveStats|TestCaptureYourIP' -v`
Expected: PASS; no gofmt/vet output.

- [ ] **Step 7: Commit**

```bash
git add internal/daemon/
git commit -m "feat(daemon): IP probe state, pre-connect capture, fillLiveStats IPs"
```

---

## Task 4: Daemon probe loop (post-connect + self-heal)

**Files:**
- Modify: `internal/daemon/daemon.go`
- Test: `internal/daemon/daemon_ipprobe_test.go`

- [ ] **Step 1: Write failing tests** — add to `internal/daemon/daemon_ipprobe_test.go`

```go
// Proxy mode: yourIP from the direct probe (clears pre-connect), vpnIP from the
// via-netstack probe; ipProbing cleared after the first probe.
func TestProbeIPsOnceProxyMode(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.yourIP, d.yourIPPreConnect, d.ipProbing = "pre.connect.ip", true, true
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil }
	d.locateVia = func(ctx context.Context, _ *vpn.Connection) (string, error) { return "185.98.169.79", nil }

	d.probeIPsOnce(d.conn, "proxy", true)

	if d.yourIP != "72.14.201.205" || d.yourIPPreConnect {
		t.Errorf("proxy yourIP = %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
	if d.vpnIP != "185.98.169.79" {
		t.Errorf("proxy vpnIP = %q", d.vpnIP)
	}
	if d.ipProbing {
		t.Errorf("ipProbing should be cleared after first probe")
	}
}

// Tunnel mode: vpnIP from the direct (tunneled) probe; yourIP keeps the
// pre-connect capture; via-netstack probe is NOT called.
func TestProbeIPsOnceTunnelMode(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.yourIP, d.yourIPPreConnect, d.ipProbing = "pre.connect.ip", true, true
	d.locate = func(ctx context.Context) (string, error) { return "185.98.169.79", nil }
	d.locateVia = func(ctx context.Context, _ *vpn.Connection) (string, error) {
		t.Fatal("locateVia must not be called in tunnel mode")
		return "", nil
	}

	d.probeIPsOnce(d.conn, "tunnel", true)

	if d.vpnIP != "185.98.169.79" {
		t.Errorf("tunnel vpnIP = %q", d.vpnIP)
	}
	if d.yourIP != "pre.connect.ip" || !d.yourIPPreConnect {
		t.Errorf("tunnel yourIP changed: %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// A failed probe leaves the prior value and self-heals on the next call.
func TestProbeIPsSelfHeal(t *testing.T) {
	d := newProbeTestDaemon(t)
	calls := 0
	d.locate = func(ctx context.Context) (string, error) {
		calls++
		if calls == 1 {
			return "", context.DeadlineExceeded
		}
		return "185.98.169.79", nil
	}
	d.probeIPsOnce(d.conn, "tunnel", true)
	if d.vpnIP != "" {
		t.Errorf("after fail vpnIP = %q, want empty", d.vpnIP)
	}
	d.probeIPsOnce(d.conn, "tunnel", false)
	if d.vpnIP != "185.98.169.79" {
		t.Errorf("after heal vpnIP = %q", d.vpnIP)
	}
}
```

Add this helper. `probeIPsOnce` takes the mode **explicitly** (see Step 3), so the test never
needs `conn.Mode()` — which can't be set outside a real `Connect()`. The `conn` only needs to be
a non-nil pointer for `storeIP`'s `d.conn == conn` gating; `locate`/`locateVia` are stubbed so it
is never dereferenced for the network:

```go
func newProbeTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	return &Daemon{ctx: context.Background(), conn: vpn.NewConnection(nil, nil)}
}
```

> `vpn.NewConnection(nil, nil)` yields a usable zero-state `*vpn.Connection`. Import
> `"github.com/YourDoritos/pvpn/internal/vpn"` in the test file. Do **not** try to make the test
> produce `conn.Mode()=="proxy"`: the unexported `mode` field is set only inside `Connect()` and
> has no setter — this is exactly why `probeIPsOnce` takes `mode` as a parameter.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/daemon/ -run TestProbeIPs -v` → FAIL (`probeIPsOnce` undefined).

- [ ] **Step 3: Implement the probe loop + once** in `internal/daemon/daemon.go` (near
  `probeLatencyLoop`)

```go
// probeIPsLoop probes Your-IP / VPN-IP once immediately after connect and then
// every ipProbeInterval, so a failed or changed reading self-heals without a
// reconnect. Mirrors probeLatencyLoop's guards.
func (d *Daemon) probeIPsLoop(conn *vpn.Connection) {
	d.probeIPsOnce(conn, conn.Mode(), true) // immediate first probe; clears ipProbing

	ticker := time.NewTicker(ipProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			d.mu.RLock()
			cur := d.conn
			d.mu.RUnlock()
			if cur == nil || cur != conn {
				return // disconnected or superseded
			}
			if conn.State() != vpn.StateConnected {
				continue
			}
			d.probeIPsOnce(conn, conn.Mode(), false)
		}
	}
}

// probeIPsOnce performs the mode-appropriate location reads and stores them.
// mode is passed in (not read from conn) so it is unit-testable without a real
// Connect(). Proxy: yourIP via the direct path (clears pre-connect), vpnIP via
// the netstack. Tunnel: vpnIP via the direct (tunneled) path; yourIP keeps the
// pre-connect capture. When first is set, ipProbing is cleared afterwards. Each
// read has its own timeout; a failed read leaves the prior value in place.
func (d *Daemon) probeIPsOnce(conn *vpn.Connection, mode string, first bool) {
	if mode == "proxy" {
		if ip, ok := d.runLocate(func(ctx context.Context) (string, error) { return d.locateIP(ctx) }); ok {
			d.storeIP(conn, func() { d.yourIP = ip; d.yourIPPreConnect = false })
		}
		if ip, ok := d.runLocate(func(ctx context.Context) (string, error) { return d.locateIPVia(ctx, conn) }); ok {
			d.storeIP(conn, func() { d.vpnIP = ip })
		}
	} else {
		if ip, ok := d.runLocate(func(ctx context.Context) (string, error) { return d.locateIP(ctx) }); ok {
			d.storeIP(conn, func() { d.vpnIP = ip })
		}
	}

	if first {
		d.storeIP(conn, func() { d.ipProbing = false })
	}
}

// runLocate runs one location read under its own timeout. Returns ("", false) on
// error or empty.
func (d *Daemon) runLocate(fn func(ctx context.Context) (string, error)) (string, bool) {
	ctx, cancel := context.WithTimeout(d.ctx, ipProbeTimeout)
	defer cancel()
	ip, err := fn(ctx)
	if err != nil || ip == "" {
		return "", false
	}
	return ip, true
}

// storeIP applies set under d.mu only while conn is still the live connection,
// so a probe that finishes after a reconnect cannot write stale state.
func (d *Daemon) storeIP(conn *vpn.Connection, set func()) {
	d.mu.Lock()
	if d.conn == conn {
		set()
	}
	d.mu.Unlock()
}
```

> The test's `d.conn == conn` gating relies on `storeIP`; set `d.conn = conn` in the test helper.

- [ ] **Step 4: Kick the loop** at the connect tail, next to the latency loop
  (`daemon.go:1002`):

```go
	go d.broadcastStats(conn)
	go d.probeLatencyLoop(conn)
	go d.probeIPsLoop(conn)
```

- [ ] **Step 5: Run tests + gates**

Run: `gofmt -l internal/daemon/ && go vet ./internal/daemon/ && go test ./internal/daemon/ -race -run TestProbeIPs -v`
Expected: PASS; clean.

- [ ] **Step 6: Commit**

```bash
git add internal/daemon/
git commit -m "feat(daemon): async IP probe loop with 60s self-heal"
```

---

## Task 5: TUI render + i18n (combined — i18n key tests require both together)

**Files:**
- Modify: `internal/tui/status.go`, `internal/tui/dashboard.go`
- Modify: `internal/i18n/locales/en.toml`, `de.toml`, `fr.toml`
- Test: `internal/tui/status_livestats_test.go`, `internal/tui/dashboard_test.go`

> i18n `TestUsedKeysExist` / `TestNoUnusedKeys` enforce that every key used in `internal/tui`
> exists in en.toml **and** every en.toml key is used. So the TUI edits (which stop using
> `status.exit_ip` and start using the new keys) and the catalog edits must land together.

- [ ] **Step 1: Write/adjust the failing tests**

Two existing tests **must change** because they assert the exit-IP behaviour that is going away:
- `internal/tui/status_livestats_test.go` → `TestStatusShowsRatesLatencyExit` (asserts the exit-IP
  value `"203.0.113.9"` renders) and `TestStatusOmitsUnknownStats` (references `status.exit_ip`).
- `internal/tui/dashboard_test.go:33` only *includes* `ExitIP` in the input `StatusData` without
  asserting it, and `ExitIP` stays in `StatusData`, so that line still compiles — updating it is
  optional.

Construction pattern (the real one, confirmed in both test files — there is **no**
`newTestStatusModel` helper): `m := NewStatusModel(); m.SetSize(80, 24);
m.SetConnectedFromDaemon(&ipc.StatusData{...})`. Driving the new fields through
`SetConnectedFromDaemon` also exercises the set-from-data copy path (status.go:202). Rewrite the
two tests above to assert the new rows, and add:

```go
func TestStatusShowsLiveIPs(t *testing.T) {
	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State: "connected", Mode: "proxy",
		VPNIP: "185.98.169.79", YourIP: "72.14.201.205",
	})
	out := strings.Join(m.statsRows(), "\n")
	if !strings.Contains(out, i18n.T("status.vpn_ip")) || !strings.Contains(out, "185.98.169.79") {
		t.Errorf("VPN IP row missing: %q", out)
	}
	if !strings.Contains(out, i18n.T("status.your_ip")) || !strings.Contains(out, "72.14.201.205") {
		t.Errorf("Your IP row missing: %q", out)
	}
	if strings.Contains(out, i18n.T("status.exit_ip")) {
		t.Errorf("exit IP row should be gone: %q", out)
	}
}

func TestStatusIPProbingAndPreConnect(t *testing.T) {
	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{State: "connected", Mode: "tunnel", IPProbing: true})
	if out := strings.Join(m.statsRows(), "\n"); !strings.Contains(out, i18n.T("status.ip_checking")) {
		t.Errorf("want checking…: %q", out)
	}
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State: "connected", Mode: "tunnel",
		YourIP: "72.14.201.205", YourIPPreConnect: true,
	})
	if out := strings.Join(m.statsRows(), "\n"); !strings.Contains(out, i18n.T("status.ip_before_connect")) {
		t.Errorf("want (before connect) marker: %q", out)
	}
}
```

> Mirror the exact constructor/method names from the existing tests if they differ (e.g. the
> connected-setter may be named slightly differently — the summary points at `SetConnectedFromDaemon`
> around status_livestats_test.go:29). The assertions (label + value present, marker present,
> exit-IP absent) are what matter.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui/ -run 'IP|LiveIPs|Probing' -v` → FAIL (fields/keys undefined).

- [ ] **Step 3: Model fields** in `internal/tui/status.go` — replace `exitIP string`
  (`status.go:49`) with:

```go
	vpnIP            string // observed VPN egress IP (live)
	yourIP           string // real IP (live in proxy; pre-connect capture in tunnel)
	yourIPPreConnect bool   // yourIP is a pre-connect snapshot (tunnel mode)
	ipProbing        bool   // initial probe in flight ("checking…")
```

- [ ] **Step 4: Reset** — in the reset block (`status.go:145`), replace `m.exitIP = ""` with:

```go
	m.vpnIP = ""
	m.yourIP = ""
	m.yourIPPreConnect = false
	m.ipProbing = false
```

- [ ] **Step 5: Set from full status** (`status.go:202`), replace `m.exitIP = data.ExitIP`:

```go
	m.vpnIP = data.VPNIP
	m.yourIP = data.YourIP
	m.yourIPPreConnect = data.YourIPPreConnect
	m.ipProbing = data.IPProbing
```

- [ ] **Step 6: Poll copy-through** (`status.go:320-322`) — replace the `if msg.stats.ExitIP != ""`
  guard. **Do not** reuse the non-empty guard; copy through so a cleared/failed value surfaces as
  `—` and a reconnect shows `checking…`:

```go
			m.vpnIP = msg.stats.VPNIP
			m.yourIP = msg.stats.YourIP
			m.yourIPPreConnect = msg.stats.YourIPPreConnect
			m.ipProbing = msg.stats.IPProbing
```

Update the nearby comment (it currently explains keeping the static exit IP) to reflect that the
probed IPs are copied through live.

- [ ] **Step 7: Add the `ipRowValue` helper** in `internal/tui/status.go` (near `kvRow`)

```go
// ipRowValue formats a live-probed IP cell: the value, or "checking…" while the
// initial probe is in flight, or "—" once a probe has returned empty/failed.
// preConnect appends a dim "(before connect)" marker (tunnel-mode Your IP).
func ipRowValue(ip string, preConnect, probing bool) string {
	if ip == "" {
		if probing {
			return StyleDim.Render(i18n.T("status.ip_checking"))
		}
		return StyleDim.Render("—")
	}
	if preConnect {
		return ip + " " + StyleDim.Render("("+i18n.T("status.ip_before_connect")+")")
	}
	return ip
}
```

> Confirm `StyleDim` exists in `internal/tui/theme.go` (used elsewhere for the span label); if the
> dim style has a different name, use that.

- [ ] **Step 8: Render rows — full view** `statsRows()` (`status.go:559`). Replace the
  `if m.exitIP != "" { ... status.exit_ip ... }` block (`status.go:568-569`) with two
  always-present rows (VPN first):

```go
	rows = append(rows,
		kvRow(i18n.T("status.vpn_ip"), ipRowValue(m.vpnIP, false, m.ipProbing)),
		kvRow(i18n.T("status.your_ip"), ipRowValue(m.yourIP, m.yourIPPreConnect, m.ipProbing)),
	)
```

- [ ] **Step 9: Render rows — dashboard** `dashLiveContent()` (`dashboard.go:183`). Replace the
  `if m.exitIP != "" { ... status.exit_ip ... }` block (`dashboard.go:186-187`) with the same two
  rows:

```go
	rows = append(rows,
		kvRow(i18n.T("status.vpn_ip"), ipRowValue(m.vpnIP, false, m.ipProbing)),
		kvRow(i18n.T("status.your_ip"), ipRowValue(m.yourIP, m.yourIPPreConnect, m.ipProbing)),
	)
```

Update the `dashLiveContent` doc comment (`dashboard.go:178`) from "exit IP" to "VPN IP / Your IP".

- [ ] **Step 10: `statusLabelKeys`** (`status.go:583`) — remove `"status.exit_ip"`, add
  `"status.vpn_ip"` and `"status.your_ip"`:

```go
	"status.handshake", "status.rate", "status.latency", "status.vpn_ip", "status.your_ip",
	"status.proxy_active",
```

- [ ] **Step 11: i18n catalogs** — in each of `en.toml`, `de.toml`, `fr.toml`: remove the
  `"status.exit_ip"` line and add the four new keys. Suggested strings:

`en.toml`:
```toml
"status.vpn_ip" = "VPN IP"
"status.your_ip" = "Your IP"
"status.ip_checking" = "checking…"
"status.ip_before_connect" = "before connect"
```
`de.toml`:
```toml
"status.vpn_ip" = "VPN-IP"
"status.your_ip" = "Deine IP"
"status.ip_checking" = "prüfe…"
"status.ip_before_connect" = "vor Verbindung"
```
`fr.toml`:
```toml
"status.vpn_ip" = "IP VPN"
"status.your_ip" = "Votre IP"
"status.ip_checking" = "vérification…"
"status.ip_before_connect" = "avant connexion"
```

> Keep each file's existing key ordering/section style. If a locale-parity test exists, all three
> must carry the same keys.

- [ ] **Step 12: Run tests + gates**

Run: `gofmt -l internal/tui/ internal/i18n/ && go vet ./internal/tui/ ./internal/i18n/ && go test ./internal/tui/ ./internal/i18n/ -race`
Expected: no gofmt output; vet clean; all tests pass (incl. `TestUsedKeysExist`,
`TestNoUnusedKeys`).

- [ ] **Step 13: Commit**

```bash
git add internal/tui/ internal/i18n/
git commit -m "feat(tui): show live VPN IP / Your IP; drop listed exit IP; i18n"
```

---

## Task 6: Integration, full gates, and on-device verification

**Files:** none (verification only).

- [ ] **Step 1: Cross-platform build**

Run: `GOOS=darwin GOARCH=arm64 go build ./... && GOOS=linux GOARCH=amd64 go build ./...`
Expected: both succeed.

- [ ] **Step 2: Full race test suite**

Run: `go test ./... -race`
Expected: PASS.

- [ ] **Step 3: Lint (per-GOOS) + vet + mod tidy stability**

```bash
GOOS=darwin ~/go/bin/golangci-lint run ./... && GOOS=linux ~/go/bin/golangci-lint run ./...
go vet ./...
go mod tidy && git diff --exit-code go.mod go.sum
```
Expected: 0 issues; no tidy diff. (No new deps are introduced.)

- [ ] **Step 4: Build binaries**

Run: `make build`
Expected: `./pvpnd ./pvpn ./pvpnctl` produced.

- [ ] **Step 5: On-device manual verification** (Patrick runs; needs a live Proton login + sudo
  daemon — do not automate). Capture the result in the PR.

  - **Proxy mode:** connect in proxy mode; the Live panel shows **VPN IP** and **Your IP** with
    *different* values; VPN IP matches `curl -x http://127.0.0.1:3128 -s https://ifconfig.me`;
    Your IP matches a direct `curl -s https://ifconfig.me`. No `(before connect)` marker.
  - **Tunnel mode:** connect in tunnel mode; **VPN IP** is live; **Your IP** shows the
    pre-connect address with the `(before connect)` marker.
  - **Transient:** at connect the rows briefly read `checking…`; a server with a blocked probe
    settles to `—` and self-heals within ~60s.
  - **No listed exit IP** row remains anywhere.

- [ ] **Step 6: Push + open PR** (ask the user before pushing/opening per usual).

```bash
git push -u origin feat/tui-live-ips
gh pr create --repo pmcb87/pVPN --base main --title "feat(tui): live-probed VPN IP / Your IP in Status panel" --body "<desc>"
```
Confirm `gh pr view --json isCrossRepository` → `false`. PR body ends with the standard
attribution block.

---

## Notes carried from spec review

- **Do not reuse the non-empty copy guard** for the new fields (Task 5, Step 6) — a cleared/failed
  probe must be able to surface as `—`.
- **Register `status.vpn_ip` / `status.your_ip` in `statusLabelKeys`** (Task 5, Step 10) for
  correct label-column width (esp. German).
- **Reset before pre-connect capture** (Task 3, Steps 2→3) so the capture is not wiped.
- **Sharp edge:** `GetLocationVia` must preserve the pinned-host rewrite (Task 1) or TLS to
  `api.protonvpn.ch` fails through the tunnel — covered by `TestGetLocationViaUsesDialerAndPinning`.

## Remember
- DRY (shared `pinnedDial`, shared `doRequest` path), YAGNI (IP only; no Country/ISP), TDD,
  frequent commits.
- Treat the user's real IP as private: never log it; it only ever goes to Proton's own endpoint.
- Merge gate unchanged: Linux `build` green (incl. darwin cross-compile) + darwin suite green
  locally; a hosted-macOS runner *cancellation* (0 steps) counts as capacity, a genuine macOS
  test *failure* blocks.
