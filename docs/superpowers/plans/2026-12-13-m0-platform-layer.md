# M0: Platform Layer Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers-extended-cc:subagent-driven-development (if subagents available) or superpowers-extended-cc:executing-plans to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Refactor pVPN so it compiles, vets and unit-tests on macOS (`darwin/arm64`, `darwin/amd64`) with **zero change to Linux behaviour**, by moving every OS-specific piece behind a small interface or a build-tagged per-OS function, with darwin implementations that are stubs (returning `platform.ErrUnsupported` or a documented no-op) until M1/M2 fill them in.

**Architecture:** The shared orchestrator `vpn.Connection` and the shared `daemon.Daemon` stop naming Linux-typed concrete structs directly. OS-specific behaviour lives in `*_linux.go` / `*_darwin.go` files selected by Go build constraints. Where a shared file must hold a reference to an OS-specific implementation, that reference becomes a small interface (`Tunnel`, `Router`, `KillSwitch`, `netEvents`) obtained from a per-OS constructor function; the existing Linux concrete managers are reached through thin adapters so their internals stay byte-identical. Leaf helpers with no shared state (`hasDefaultRoute`, `ForceCleanup`, the sysctl hardener, pre-boot writers, `VerifyKillSwitch`, the stealth SO_MARK call) become per-OS functions with identical signatures on both platforms.

**Tech Stack:** Go 1.26.x, build constraints (`//go:build linux` / `//go:build darwin`), existing deps (wireguard-go, wgctrl, netlink, godbus, go-vpn-lib, go-srp). No new third-party dependencies in M0.

**Spec:** `docs/superpowers/specs/2026-12-13-pvpn-macos-and-proxy-mode-design.md` (§2.2, §5 M0, §6.2, §14).

---

## Scope note / deliberate deviations from the spec's interface sketch

The spec §6.2 sketches the *target* platform interfaces. M0 introduces them in the **lowest-risk shape that requires no Linux call-site rewrites**, and later milestones widen them:

- **`KillSwitch`** in M0 matches the existing concrete method set: `Enable(serverIP net.IP, apiIPs []net.IP) error`, `Disable() error`, `IsEnabled() bool`, `RefreshAPIIPs(ips []net.IP) error`. The spec's `KillSwitchConfig{TunnelIf,...}` and `Verify()` method are **deferred to M2**, where the macOS pf kill switch actually needs the tunnel interface name. `VerifyKillSwitch()` stays a package-level function (the daemon calls it that way) and is split per-OS.
- **`Tunnel`** carries a unified `TunnelConfig` (superset of `WireGuardConfig` + `StealthConfig`); the Linux adapters translate it back to the managers' existing config structs, which are left untouched.
- **`Router`** matches the spec: `Up(tunnelIf string, serverIP net.IP) error`, `Down() error`, `RefreshLAN()`.

These are conscious, documented choices, not omissions.

---

## Ground rules for every task

- **Linux stays green the entire time.** After every task, `go build ./... && go vet ./... && go test ./...` on Linux (amd64) must pass exactly as before M0. The existing 25 test files are the regression net; do not change their *assertions*. Three mechanical test edits are explicitly permitted and called out where they occur (Task 6: the `tunnelLink()` reference in `connection_test.go`; Task 6: `NewRouteManager` calls in route tests; Task 10: file renames). Nothing else in a test file changes.
- **Darwin goes green only at the end.** Tasks 2–9 each make incremental darwin progress and keep Linux green; the full `GOOS=darwin` build/vet/test is the exit gate of Task 10. During tasks 2–9, verify darwin progress at the *package* level (`GOOS=darwin GOARCH=arm64 go build ./internal/<pkg>`), knowing other packages may still fail — and only assert "no output (success)" for a package the task actually completes.
- **This is a refactor, so TDD is adapted** (see @superpowers-extended-cc:test-driven-development for the discipline, applied here as): the "failing" check is usually a compile check or a behaviour-preservation check, and the invariant is the untouched existing suite. Add a *new* focused test only where a task introduces genuinely new behaviour (Task 6 name-resolution; the darwin stubs' `ErrUnsupported`, tested in macOS CI via `_darwin_test.go`).
- **No behaviour change means byte-for-byte on Linux**: moved code keeps its logic; only its file location and (for interfaces) the way it is constructed change. When in doubt, move code verbatim.
- **Darwin stub convention:** a darwin stub returns `platform.ErrUnsupported` when a caller would act on its result, or is a documented no-op when the Linux side has no observable effect that matters before M1/M2 (sysctl hardening, pre-boot writers, `ForceCleanup`, `VerifyKillSwitch`). Each stub carries a `// M1:` or `// M2:` comment naming the milestone that replaces it.
- **Build tags:** modern form `//go:build linux` (first line) or `//go:build darwin`, followed by a blank line.

---

## File map (what this milestone creates or moves)

**New shared files (no build tag)**
- `internal/platform/platform.go` — `ErrUnsupported` sentinel.
- `internal/vpn/tunnel.go` — `Tunnel` / `Router` / `KillSwitch` interfaces, `TunnelConfig`, and the relocated `PeerStats` + `DefaultVPNAddress`.
- `internal/vpn/apihosts.go` — relocated `ResolveAPIHosts` (OS-neutral; just happens to live in `killswitch.go` today).

**`internal/stealth`**
- `tlsbind.go` (modify) — the SO_MARK call in `dialTCP`'s `Control` callback (line 99) calls a build-tagged `setSockMark`.
- Create `tlsbind_mark_linux.go` (SO_MARK) and `tlsbind_mark_darwin.go` (no-op).
- `stealth.go` (modify) — add `InterfaceName()` method.

**`internal/vpn`** (per-OS files; logic moved verbatim from the named source)
- `defaultroute_linux.go` / `defaultroute_darwin.go` — `hasDefaultRoute`, `WaitForDefaultRoute` (from `connection.go`).
- `cleanup.go`, `sysctl.go`, `preboot.go` → add `//go:build linux`; create `cleanup_darwin.go`, `sysctl_darwin.go`, `preboot_darwin.go`. `preboot.go` paths → `config.DataDir()`.
- `wireguard.go`, `killswitch.go`, `routes.go` → add `//go:build linux` (Task 8, after shared symbols are relocated).
- `tunnel_linux.go` / `tunnel_darwin.go` — `newTunnel(protocol, onLog)`, Linux WG+Stealth adapters.
- `router_linux.go` / `router_darwin.go` — `newRouter(onLog)`.
- `killswitch_ctor_linux.go` / `killswitch_ctor_darwin.go` — `newKillSwitch()`; darwin `VerifyKillSwitch`, `clearLeftoverKillSwitch`.
- `clearks_linux.go` — Linux `clearLeftoverKillSwitch` (the inline `nft delete table` from `connection.go:326`).
- `tunnel_darwin_test.go` — macOS-only stub assertions.

**`internal/config`**
- `paths.go` → keep assignable package **vars** and accessors; move OS-specific string literals to `paths_linux.go` / `paths_darwin.go`.

**`internal/ipc`**
- `protocol.go` → if `SocketPath` is a bare Linux const used by shared code, split to `protocol_linux.go` / `protocol_darwin.go` (or source it from `config`); decided in Task 5/9.

**`internal/daemon`**
- `netmon.go`, `sleep.go` → `//go:build linux`.
- Create `netevents.go` (shared `netEvents` interface), `netevents_darwin.go`.

**CI / tests**
- `.github/workflows/ci.yml` — add a `build-macos` job (Task 10).
- Rename Linux-only test files to `*_linux_test.go` (Task 10).

**Explicitly NOT touched in M0** (verified to already compile on darwin; changing them belongs to later milestones):
- `internal/api/*` (session key `/etc/machine-id` → `kern.uuid` is **M1**).
- `internal/network/*` (darwin `scutil` DNS backend is **M2**; the package already compiles on darwin).
- `install.sh` / `uninstall.sh` darwin branch and launchd plist are **M1**.
- `localagent.go`, `portforward.go` (no netlink/unix/syscall deps).

---

## Task 1: Shared `platform.ErrUnsupported`

**Files:**
- Create: `internal/platform/platform.go`

- [ ] **Step 1: Create the package**

```go
// Package platform holds sentinels shared by per-OS implementations.
package platform

import "errors"

// ErrUnsupported is returned by a darwin (or linux) stub for behaviour
// that the current milestone has not implemented on this OS yet.
var ErrUnsupported = errors.New("pvpn: not supported on this platform")
```

- [ ] **Step 2: Verify it builds on both OSes**

Run: `go build ./internal/platform && GOOS=darwin GOARCH=arm64 go build ./internal/platform`
Expected: no output (success) for both.

- [ ] **Step 3: Confirm Linux suite still green**

Run: `go test ./...`
Expected: PASS (unchanged from before M0).

> No unit test: this package is a single sentinel `var` with no behaviour. Its correctness is exercised by the darwin stub tests added in later tasks.

- [ ] **Step 4: Commit**

```bash
git add internal/platform/platform.go
git commit -m "feat(platform): add shared ErrUnsupported sentinel"
```

---

## Task 2: Split the stealth SO_MARK call by platform

The first `GOOS=darwin` build break is `internal/stealth/tlsbind.go:99: undefined: syscall.SO_MARK`. **The SO_MARK syscall is in `dialTCP`'s `net.Dialer.Control` callback (lines 92–100), not in `SetMark`** (which, at lines 199–205, only stores `b.fwmark`). On Linux the callback sets `SO_MARK` so WireGuard-over-TLS packets are marked for policy routing; on macOS there is no `SO_MARK` and the host route to the server (added in M2) prevents loops, so the darwin version is a no-op.

**Files:**
- Modify: `internal/stealth/tlsbind.go` (the `Control` callback around lines 92–100)
- Create: `internal/stealth/tlsbind_mark_linux.go`
- Create: `internal/stealth/tlsbind_mark_darwin.go`

- [ ] **Step 1: Read the real SO_MARK site**

Run: `sed -n '88,102p' internal/stealth/tlsbind.go`
Confirm the `Control: func(network, address string, c syscall.RawConn) error { ... c.Control(func(fd uintptr){ ... syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, int(b.fwmark)) ...}) }` shape.

- [ ] **Step 2: Replace the inner syscall with a build-tagged helper**

Inside the `c.Control(func(fd uintptr){ ... })` body, replace the `syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, int(b.fwmark))` call with `err = setSockMark(int(fd), int(b.fwmark))` (keep the surrounding error handling and the `b.fwmark == 0` early-return exactly as they are). Remove the now-unused `syscall` import from `tlsbind.go` only if nothing else there uses it (check first; `syscall.RawConn` in the signature keeps it needed, so likely leave the import).

- [ ] **Step 3: Create the Linux helper (the moved syscall)**

`internal/stealth/tlsbind_mark_linux.go`:

```go
//go:build linux

package stealth

import "golang.org/x/sys/unix"

// setSockMark sets SO_MARK on fd so WireGuard-over-TLS packets are
// marked for pVPN's policy routing.
func setSockMark(fd, mark int) error {
	return unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_MARK, mark)
}
```

(If the original used `syscall.SetsockoptInt`/`syscall.SOL_SOCKET`/`syscall.SO_MARK`, keep that package verbatim instead — the only requirement is that the SO_MARK constant lives in a Linux-only file.)

- [ ] **Step 4: Create the darwin no-op**

`internal/stealth/tlsbind_mark_darwin.go`:

```go
//go:build darwin

package stealth

// setSockMark is a no-op on macOS: there is no SO_MARK. Loop prevention
// is handled by the host route to the server added by the macOS router.
// M2: confirm no marking is needed once the darwin router lands.
func setSockMark(fd, mark int) error { return nil }
```

- [ ] **Step 5: Verify both OSes build this package**

Run: `go build ./internal/stealth && GOOS=darwin GOARCH=arm64 go build ./internal/stealth`
Expected: no output for both (the SO_MARK break is gone). `vishvananda/netlink` and `wgctrl` do compile on darwin, so `stealth.go`'s netlink use is not a blocker here.

- [ ] **Step 6: Linux suite green**

Run: `go test ./internal/stealth/... && go test ./...`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/stealth/tlsbind.go internal/stealth/tlsbind_mark_linux.go internal/stealth/tlsbind_mark_darwin.go
git commit -m "refactor(stealth): move SO_MARK behind per-OS setSockMark"
```

---

## Task 3: Per-OS default-route helpers

`connection.go` references `netlink` in `hasDefaultRoute` (lines ~1043–1063, the `netlink.RouteListFiltered(netlink.FAMILY_V4, ...)` call) and its caller `WaitForDefaultRoute`. Moving both to per-OS files removes **one** of the three netlink references from the shared orchestrator (the other two — the `tunnelLink()` method at line 104 and the `var tunnelLink netlink.Link` at line 343 — go in Task 6). `connection.go` therefore still imports `netlink` after this task; it loses the import only after Task 6.

**Files:**
- Modify: `internal/vpn/connection.go` (cut `hasDefaultRoute`, `WaitForDefaultRoute`; keep `waitForNetwork`, which calls them)
- Create: `internal/vpn/defaultroute_linux.go`
- Create: `internal/vpn/defaultroute_darwin.go`

- [ ] **Step 1: Read the functions to move**

Run: `sed -n '1006,1063p' internal/vpn/connection.go`
Identify `WaitForDefaultRoute(ctx, timeout)`, `hasDefaultRoute()`, and the netlink call.

- [ ] **Step 2: Create the Linux file (verbatim move)**

`internal/vpn/defaultroute_linux.go` with `//go:build linux`, the `package vpn` clause, the `netlink`/`context`/`time` imports those functions need, and the two functions moved verbatim. Remove them from `connection.go`. Leave `connection.go`'s `netlink` import in place (still used by `tunnelLink()` until Task 6).

- [ ] **Step 3: Create the darwin stub**

`internal/vpn/defaultroute_darwin.go`:

```go
//go:build darwin

package vpn

import (
	"context"
	"time"
)

// M1: implement using the PF_ROUTE table so proxy-mode connects don't
// stall on the 90s WaitForDefaultRoute gate (spec §5 M1, §6.2).
func hasDefaultRoute() bool { return false }

func WaitForDefaultRoute(ctx context.Context, timeout time.Duration) bool { return false }
```

- [ ] **Step 4: Verify builds**

Run: `go build ./internal/vpn 2>&1 | head` (Linux: success) and `GOOS=darwin GOARCH=arm64 go build ./internal/vpn 2>&1 | head` (still fails later in the package — expected; confirm the error is no longer about `hasDefaultRoute`/`RouteListFiltered`).

- [ ] **Step 5: Linux suite green**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/vpn/connection.go internal/vpn/defaultroute_linux.go internal/vpn/defaultroute_darwin.go
git commit -m "refactor(vpn): move default-route helpers behind per-OS files"
```

---

## Task 4: Build-tag cleanup / sysctl / preboot; darwin no-op stubs

These three files are Linux-only (netlink, `/proc/sys`, nftables + `/var/lib/pvpn`). Tag them Linux and add darwin no-op stubs so shared `connection.go` (which calls `ForceCleanup`, `newSysctlHardener`, and pre-boot writers) compiles on darwin. Also switch `preboot.go`'s hardcoded data paths to `config.DataDir()` (behaviour-neutral on Linux, where `DataDir()` == `/var/lib/pvpn`; required by spec §6.4). There is no `config → vpn` import cycle, so importing `config` from `preboot.go` is safe.

**Files:**
- Modify: `internal/vpn/cleanup.go`, `internal/vpn/sysctl.go`, `internal/vpn/preboot.go`
- Create: `internal/vpn/cleanup_darwin.go`, `internal/vpn/sysctl_darwin.go`, `internal/vpn/preboot_darwin.go`

- [ ] **Step 1: Tag the three Linux files**

Add `//go:build linux` + blank line as the first lines of `cleanup.go`, `sysctl.go`, `preboot.go`.

- [ ] **Step 2: Switch preboot paths to `config.DataDir()`**

In `preboot.go`, replace the `prebootDir = "/var/lib/pvpn"`, `prebootRulesPath`, `prebootStatePath`, `apiIPsPath` literals so they derive from `config.DataDir()` (e.g. `filepath.Join(config.DataDir(), "preboot.nft")`). On Linux `config.DataDir()` returns `/var/lib/pvpn`, so resolved paths are identical.

- [ ] **Step 3: Inventory the exact symbols shared code calls**

Run: `grep -rnE 'ForceCleanup|CleanupIfNoTunnel|newSysctlHardener|\.Apply\(|\.Revert\(|WritePrebootKillSwitch|LoadPinnedAPIIPs|ClearPrebootKillSwitch' internal cmd | grep -v _test | grep -v _linux`
Every symbol listed needs a darwin counterpart with the **exact same signature**. Note in particular (verified): `sysctlHardener` has `Apply()` (**no return value**) and `Revert()` (**not `Restore`**); `connection.go` calls `c.sysctl.Apply()` (ignored return) and `c.sysctl.Revert()`.

- [ ] **Step 4: Create `cleanup_darwin.go`**

```go
//go:build darwin

package vpn

// M2: implement macOS teardown (remove pvpn routes, scutil keys, flush
// the pf anchor when killswitch.state is absent — spec §8.6).
func ForceCleanup()      {}
func CleanupIfNoTunnel() {}
```

- [ ] **Step 5: Create `sysctl_darwin.go` (method names must match exactly)**

```go
//go:build darwin

package vpn

// sysctlHardener is a no-op on macOS. The Linux version sets ARP/rp_filter
// sysctls (F-10); there is no equivalent knob used here on macOS.
type sysctlHardener struct{}

func newSysctlHardener() *sysctlHardener { return &sysctlHardener{} }
func (h *sysctlHardener) Apply()  {}
func (h *sysctlHardener) Revert() {}
```

- [ ] **Step 6: Create `preboot_darwin.go` (match signatures from Step 3)**

```go
//go:build darwin

package vpn

import "net"

// M2: macOS has no pre-boot kill switch (no equivalent of the systemd
// pre-boot unit). The boot-time gap is documented in the README (spec §8.4).
func WritePrebootKillSwitch(serverIP net.IP, apiIPs []net.IP) error { return nil }
func ClearPrebootKillSwitch() error                                 { return nil }
func LoadPinnedAPIIPs() []string                                    { return nil }
```

(Adjust names/signatures to match `preboot.go` exactly, per Step 3.)

- [ ] **Step 7: Verify builds**

Run: `go build ./internal/vpn 2>&1 | head` (Linux success) and `GOOS=darwin GOARCH=arm64 go build ./internal/vpn 2>&1 | head` (errors now only about the managers/netlink/shared-symbols — Tasks 6–8).

- [ ] **Step 8: Linux suite green**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 9: Commit**

```bash
git add internal/vpn/cleanup.go internal/vpn/sysctl.go internal/vpn/preboot.go internal/vpn/cleanup_darwin.go internal/vpn/sysctl_darwin.go internal/vpn/preboot_darwin.go
git commit -m "refactor(vpn): tag cleanup/sysctl/preboot linux, add darwin no-ops, use DataDir"
```

---

## Task 5: Per-OS config paths

`internal/config/paths.go` hardcodes `/etc/pvpn`, `/var/lib/pvpn`, and the socket group. Split the OS-specific **string values** so darwin resolves to `/Library/Application Support/pvpn` (spec §6.4), while the accessor functions and the assignable package vars stay shared. **`configDir` and `dataDir` must remain assignable package vars** — `config_test.go` and `load_test.go` reassign them in tests; turning them into consts breaks those Linux tests.

**Files:**
- Modify: `internal/config/paths.go`
- Create: `internal/config/paths_linux.go`, `internal/config/paths_darwin.go`
- Test: `internal/config/paths_linux_test.go` (new, Linux-only)

- [ ] **Step 1: Inventory current constants/vars**

Run: `sed -n '1,120p' internal/config/paths.go`
Confirm whether `configDir`/`dataDir` are `var` or `const` today and note `SocketGroup`, the accessors (`ConfigDir()`, `DataDir()`, `ConfigFile()`, `SessionFile()`), and `FixFileOwnership`.

- [ ] **Step 2: Write a Linux-only invariant test**

`internal/config/paths_linux_test.go`:

```go
//go:build linux

package config

import "testing"

func TestLinuxPaths(t *testing.T) {
	if got := ConfigDir(); got != "/etc/pvpn" {
		t.Fatalf("ConfigDir = %q, want /etc/pvpn", got)
	}
	if got := DataDir(); got != "/var/lib/pvpn" {
		t.Fatalf("DataDir = %q, want /var/lib/pvpn", got)
	}
}
```

- [ ] **Step 3: Run it (PASS now — it is the invariant)**

Run: `go test ./internal/config -run TestLinuxPaths -v`
Expected: PASS.

- [ ] **Step 4: Move the OS literals, keep vars assignable**

`internal/config/paths_linux.go`:

```go
//go:build linux

package config

const (
	osConfigDir  = "/etc/pvpn"
	osDataDir    = "/var/lib/pvpn"
	osSocketPath = "/run/pvpn/pvpn.sock"
)
```

`internal/config/paths_darwin.go`:

```go
//go:build darwin

package config

const (
	osConfigDir  = "/Library/Application Support/pvpn"
	osDataDir    = "/Library/Application Support/pvpn"
	osSocketPath = "/var/run/pvpn/pvpn.sock"
)
```

In `paths.go`, initialise the existing **vars** from these consts, e.g. `var configDir = osConfigDir`, `var dataDir = osDataDir`. Keep `SocketGroup = "pvpn"` and all accessors shared.

- [ ] **Step 5: Decide the IPC socket path seam**

Check `internal/ipc/protocol.go` for `SocketPath`. If shared code (daemon/cmd) references `ipc.SocketPath` as a bare const, either (a) add `osSocketPath` usage via a `config` accessor the daemon reads, or (b) split `protocol.go` into `protocol_linux.go`/`protocol_darwin.go`. Prefer the smallest change; if the daemon already reads an overridable path, wire the darwin default in Task 9 and leave a `// wired in Task 9` note here. Do not break the Linux value.

- [ ] **Step 6: Verify both OSes build + Linux test still passes**

Run: `go build ./internal/config && GOOS=darwin GOARCH=arm64 go build ./internal/config && go test ./internal/config -v`
Expected: builds succeed; all config tests PASS (including the reassignment tests).

- [ ] **Step 7: Linux suite green**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/config/paths.go internal/config/paths_linux.go internal/config/paths_darwin.go internal/config/paths_linux_test.go
git commit -m "refactor(config): per-OS path literals; macOS under /Library/Application Support/pvpn"
```

---

## Task 6: `RouteManager` keyed by interface name (removes the last netlink refs from `connection.go`)

`connection.go` obtains a `netlink.Link` from the tunnel (`tunnelLink()` at line 104; `var tunnelLink netlink.Link` at line 343) and passes it to `NewRouteManager(tunnelLink, serverIP)`; `RouteManager.Up()` currently takes no args. Re-key `RouteManager` on the interface **name** and match the `Router` shape (`Up(ifName, serverIP)` / `RefreshLAN()`). This removes `netlink.Link` and `tunnelLink()` from the shared orchestrator; afterwards `connection.go` no longer imports `netlink`.

**Files:**
- Modify: `internal/vpn/routes.go` (`RouteManager` struct, `NewRouteManager`, `Up`, `Down`, `RefreshLANSnapshot`)
- Modify: `internal/vpn/connection.go` (lines ~343, 369, 389, 394, 396, 626; delete `tunnelLink()` at 104; add `InterfaceName()` use)
- Modify: `internal/vpn/wireguard.go`, `internal/stealth/stealth.go` — add `InterfaceName()`
- Modify (permitted test edits): `internal/vpn/connection_test.go` (the `c.tunnelLink()` assertion at line 76), `internal/vpn/routes_test.go`, `internal/vpn/routes_netns_test.go` (the `NewRouteManager(link,...)` calls)

- [ ] **Step 1: Add `InterfaceName()` to both managers**

`wireguard.go`: `func (m *WireGuardManager) InterfaceName() string { return InterfaceName }` (package const `InterfaceName` = `"pvpn0"`).
`stealth/stealth.go`: `func (m *StealthManager) InterfaceName() string { ... }` returning the stealth interface name (derive from `m.link` or the stealth package const, matching whatever `IfIndex()`/`Link()` use).

- [ ] **Step 2: Re-key `RouteManager`**

```go
type RouteManager struct {
	ifName   string
	serverIP net.IP
	rules    []*netlink.Rule
	// ...existing fields, minus `link`
}

func NewRouteManager() *RouteManager { return &RouteManager{} }

func (rm *RouteManager) Up(ifName string, serverIP net.IP) error {
	rm.ifName, rm.serverIP = ifName, serverIP
	link, err := netlink.LinkByName(ifName)
	if err != nil {
		return fmt.Errorf("resolve tunnel interface %q: %w", ifName, err)
	}
	// ...the existing Up() body, using `link` where it used rm.link...
}
```

Update `Down()` and `RefreshLANSnapshot()` to re-resolve the link by `rm.ifName` where they used `rm.link` (`RefreshLANSnapshot` at routes.go:339 uses it; `Down` may not). Rename `RefreshLANSnapshot()` → `RefreshLAN()` (so it satisfies `Router`), and update its callers: `connection.go:626` `routes.RefreshLANSnapshot()` → `routes.RefreshLAN()`. Keep the public `Connection.RefreshLANSnapshot()` method name (the daemon calls it) but have it call `routes.RefreshLAN()`.

- [ ] **Step 3: Update `connection.go` construction + remove netlink**

Replace the `var tunnelLink netlink.Link` (343) and its assignments (369 `sm.Link()`, 389 `wg.Link()`) with `var tunnelName string` set from `sm.InterfaceName()` / `wg.InterfaceName()`. Keep `tunnelIfIndex` as-is (still from `IfIndex()`). Change lines 394–396:

```go
routes := NewRouteManager()
routes.SetOnLog(c.onLog)
if err := routes.Up(tunnelName, serverIP); err != nil {
	return fmt.Errorf("setup routes: %w", err)
}
```

Delete the `tunnelLink()` method (104–113). Remove the now-unused `github.com/vishvananda/netlink` import from `connection.go` (confirm with `go build`).

- [ ] **Step 4: Update the permitted tests**

- `connection_test.go:76–78`: remove the `if c.tunnelLink() != nil { ... }` block (the method is gone). Keep the `c.tunnelIfIndex()` block at 79–80 unchanged (that method stays).
- `routes_test.go` / `routes_netns_test.go`: change `NewRouteManager(link, ip)` to `rm := NewRouteManager()` then `rm.Up(name, ip)` (use a test interface name such as `"lo"`, or whatever the netns test sets up). Keep every assertion on the resulting rules/routes unchanged. The netns test keeps its existing root/skip guard.

- [ ] **Step 5: Run the route + connection tests (behaviour invariant)**

Run: `go test ./internal/vpn -run 'Route|route|Connection|Tunnel' -v`
Expected: PASS (same rules/routes as before; root-only netns test skips when non-root, as before).

- [ ] **Step 6: Verify builds**

Run: `go build ./internal/vpn 2>&1 | head` (Linux success; `connection.go` no longer imports netlink) and `GOOS=darwin GOARCH=arm64 go build ./internal/vpn 2>&1 | head` (remaining errors now only about concrete managers / shared symbols — Tasks 7–8).

- [ ] **Step 7: Linux full suite green**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/vpn/routes.go internal/vpn/connection.go internal/vpn/wireguard.go internal/stealth/stealth.go internal/vpn/connection_test.go internal/vpn/routes_test.go internal/vpn/routes_netns_test.go
git commit -m "refactor(vpn): RouteManager keyed by interface name; drop netlink from connection.go"
```

---

## Task 7: Relocate shared symbols and define the platform interfaces (Linux still the only impl)

Before the manager files can be tagged `//go:build linux` (Task 8), the symbols that **shared** `connection.go` uses must be moved out of them into untagged files; otherwise tagging breaks both builds. Verified shared uses: `PeerStats` (`wireguard.go:191`; used at `connection.go:1063,1074` and by the `Tunnel` interface), `DefaultVPNAddress` (`wireguard.go:19`; used at `connection.go:361,380`), `ResolveAPIHosts` (`killswitch.go:147`; used at `connection.go:310,455,548,954` and `SetKillSwitch`). This task also defines the interfaces and `TunnelConfig`, adds `InterfaceName()` coverage, and renames the concrete `KillSwitch` struct so the name is free for the interface. No files are tagged yet, so Linux stays green and darwin stays red elsewhere.

**Files:**
- Create: `internal/vpn/tunnel.go` (interfaces + `TunnelConfig` + moved `PeerStats`, `DefaultVPNAddress`)
- Create: `internal/vpn/apihosts.go` (moved `ResolveAPIHosts` + any helpers it alone uses)
- Modify: `internal/vpn/wireguard.go` (remove moved symbols), `internal/vpn/killswitch.go` (remove `ResolveAPIHosts`; rename type `KillSwitch`→`linuxKillSwitch`), and callers of the renamed type

- [ ] **Step 1: Move `PeerStats` and `DefaultVPNAddress` into `tunnel.go`**

`internal/vpn/tunnel.go` (no build tag):

```go
package vpn

import "net"

// DefaultVPNAddress is the in-tunnel address assigned to the client.
const DefaultVPNAddress = "10.2.0.2/32"

// PeerStats is a point-in-time snapshot of a tunnel's counters.
type PeerStats struct {
	// ...move the exact fields from wireguard.go:191 verbatim...
}

// TunnelConfig is the OS-neutral superset used to bring up any tunnel.
type TunnelConfig struct {
	PrivateKey string // base64 X25519 private key
	PublicKey  string // base64 X25519 server public key
	Address    string // in-tunnel address, e.g. DefaultVPNAddress
	Endpoint   string // "ip:port" for kernel/netstack WireGuard
	ServerIP   string // entry IP (stealth)
	Port       int    // stealth TCP port
	SNI        string // stealth TLS SNI
	Protocol   string // "wireguard" | "stealth"
}

type Tunnel interface {
	Up(cfg *TunnelConfig) error
	Down() error
	Close() error
	Stats() (*PeerStats, error)
	InterfaceName() string
	IfIndex() int
}

type Router interface {
	Up(tunnelIf string, serverIP net.IP) error
	Down() error
	RefreshLAN()
}

// KillSwitch matches the existing concrete method set (see Scope note).
type KillSwitch interface {
	Enable(serverIP net.IP, apiIPs []net.IP) error
	Disable() error
	IsEnabled() bool
	RefreshAPIIPs(ips []net.IP) error
}
```

Delete `PeerStats` and `DefaultVPNAddress` from `wireguard.go`.

- [ ] **Step 2: Move `ResolveAPIHosts` into `apihosts.go`**

`internal/vpn/apihosts.go` (no build tag), `package vpn`, with `ResolveAPIHosts` moved verbatim from `killswitch.go:147` plus any helper used only by it. It uses only `net/url`, `net.LookupHost`, `net.ParseIP`, `fmt` (no netlink/nft), so it is self-contained. Remove it from `killswitch.go` — and drop `killswitch.go`'s now-unused `net/url` import (only `ResolveAPIHosts` used it; `go build` flags it immediately).

- [ ] **Step 3: Rename the concrete kill switch type**

In `killswitch.go`, rename `type KillSwitch struct` → `type linuxKillSwitch struct`, and every method receiver `(ks *KillSwitch)` → `(ks *linuxKillSwitch)`. Rename the constructor `NewKillSwitch()` → keep the name but return `*linuxKillSwitch`. Update callers that name the concrete type/constructor: `connection.go:290,543` and `SetKillSwitch` (these become the `newKillSwitch()` seam in Task 8 — for now just make them compile, e.g. keep calling `NewKillSwitch()` which now returns `*linuxKillSwitch`, assignable to the `*KillSwitch`-typed... no: `c.ks` is still the concrete pointer until Task 8). Simplest ordering: in this task, change `c.ks`'s field type is still concrete — so update the field type to `*linuxKillSwitch` here too, and `killswitch_test.go` references. Everything stays Linux-only-compilable and Linux-green; the interface swap happens in Task 8.

> If this cross-file churn feels large, it is still mechanical: it is a pure rename plus two symbol moves, with no logic change. Run `go build ./internal/vpn && go test ./internal/vpn` after each sub-edit.

- [ ] **Step 4: Verify Linux green; confirm the moved symbols resolve**

Run: `go build ./internal/vpn && go vet ./internal/vpn && go test ./...`
Expected: PASS. (darwin still red — not checked here.)

- [ ] **Step 5: Commit**

```bash
git add internal/vpn/tunnel.go internal/vpn/apihosts.go internal/vpn/wireguard.go internal/vpn/killswitch.go internal/vpn/connection.go internal/vpn/killswitch_test.go
git commit -m "refactor(vpn): relocate PeerStats/DefaultVPNAddress/ResolveAPIHosts; add platform interfaces; rename concrete kill switch"
```

---

## Task 8: Tag the Linux managers, add per-OS constructors + adapters + darwin stubs, rewire `Connection` (flips `internal/vpn` darwin-green)

Tag the concrete manager files Linux, give each interface a per-OS constructor (Linux adapter over the existing manager; darwin stub returning `ErrUnsupported`), move the inline `nft delete table` and `VerifyKillSwitch` behind per-OS seams, and change `Connection`'s fields to the interface types. After this task `internal/vpn` builds on darwin.

**Files:**
- Modify: `internal/vpn/wireguard.go`, `internal/vpn/killswitch.go`, `internal/vpn/routes.go` — add `//go:build linux`
- Create: `internal/vpn/tunnel_linux.go`, `internal/vpn/tunnel_darwin.go`
- Create: `internal/vpn/router_linux.go`, `internal/vpn/router_darwin.go`
- Create: `internal/vpn/killswitch_ctor_linux.go`, `internal/vpn/killswitch_ctor_darwin.go`
- Create: `internal/vpn/clearks_linux.go` (and the darwin half goes in `killswitch_ctor_darwin.go`)
- Create: `internal/vpn/tunnel_darwin_test.go`
- Modify: `internal/vpn/connection.go` (fields; construction sites 290/316/354/372/394/543/552; the inline nft-delete at 326; `VerifyKillSwitch` stays a free function)

- [ ] **Step 1: Tag the Linux manager files**

Add `//go:build linux` to `wireguard.go`, `killswitch.go`, `routes.go`.

- [ ] **Step 2: Linux adapters + constructors**

`internal/vpn/tunnel_linux.go`:

```go
//go:build linux

package vpn

import (
	"fmt"

	"github.com/YourDoritos/pvpn/internal/stealth"
)

// wgTunnel adapts *WireGuardManager to Tunnel.
type wgTunnel struct{ m *WireGuardManager }

func (t *wgTunnel) Up(cfg *TunnelConfig) error {
	return t.m.Up(&WireGuardConfig{
		PrivateKey: cfg.PrivateKey,
		PublicKey:  cfg.PublicKey,
		Endpoint:   cfg.Endpoint,
		Address:    cfg.Address,
	})
}
func (t *wgTunnel) Down() error             { return t.m.Down() }
func (t *wgTunnel) Close() error            { return t.m.Close() }
func (t *wgTunnel) Stats() (*PeerStats, error) { return t.m.Stats() }
func (t *wgTunnel) InterfaceName() string   { return t.m.InterfaceName() }
func (t *wgTunnel) IfIndex() int            { return t.m.IfIndex() }

// stealthTunnel adapts *stealth.StealthManager to Tunnel, translating Stats().
type stealthTunnel struct{ m *stealth.StealthManager }

func (t *stealthTunnel) Up(cfg *TunnelConfig) error {
	return t.m.Up(&stealth.StealthConfig{
		PrivateKey: cfg.PrivateKey,
		PublicKey:  cfg.PublicKey,
		ServerIP:   cfg.ServerIP,
		Port:       cfg.Port,
		SNI:        cfg.SNI,
		Address:    cfg.Address,
	})
}
func (t *stealthTunnel) Down() error  { return t.m.Down() }
func (t *stealthTunnel) Close() error { return t.m.Close() }
func (t *stealthTunnel) Stats() (*PeerStats, error) {
	rx, tx, hs, err := t.m.Stats()
	if err != nil {
		return nil, err
	}
	return &PeerStats{RxBytes: rx, TxBytes: tx, LastHandshake: hs}, nil // match PeerStats field names
}
func (t *stealthTunnel) InterfaceName() string { return t.m.InterfaceName() }
func (t *stealthTunnel) IfIndex() int          { return t.m.IfIndex() }

func newTunnel(protocol string, onLog func(string)) (Tunnel, error) {
	if protocol == "stealth" {
		sm := stealth.NewStealthManager()
		sm.OnLog = onLog
		return &stealthTunnel{m: sm}, nil
	}
	m, err := NewWireGuardManager()
	if err != nil {
		return nil, fmt.Errorf("create wireguard manager: %w", err)
	}
	return &wgTunnel{m: m}, nil
}
```

(Match `PeerStats` field names to the real struct moved in Task 7.)

`internal/vpn/router_linux.go`:

```go
//go:build linux

package vpn

func newRouter(onLog func(string)) Router {
	rm := NewRouteManager()
	rm.SetOnLog(onLog)
	return rm
}
```

`internal/vpn/killswitch_ctor_linux.go`:

```go
//go:build linux

package vpn

func newKillSwitch() (KillSwitch, error) { return NewKillSwitch() }
```

`internal/vpn/clearks_linux.go`:

```go
//go:build linux

package vpn

import "os/exec"

// clearLeftoverKillSwitch removes any stale runtime/pre-boot kill switch so a
// fresh handshake can dial out. Moved from the inline call in connection.go.
func clearLeftoverKillSwitch() {
	exec.Command("nft", "delete", "table", "inet", tableName).Run()
	_ = ClearPrebootKillSwitch()
}
```

- [ ] **Step 3: Darwin stubs**

`internal/vpn/tunnel_darwin.go`, `router_darwin.go`, `killswitch_ctor_darwin.go` provide `newTunnel`, `newRouter`, `newKillSwitch`, `VerifyKillSwitch`, and `clearLeftoverKillSwitch`, each returning `platform.ErrUnsupported` (constructors return a stub whose methods return it) or a no-op. Example `killswitch_ctor_darwin.go`:

```go
//go:build darwin

package vpn

import (
	"net"

	"github.com/YourDoritos/pvpn/internal/platform"
)

type darwinKillSwitch struct{}

func (darwinKillSwitch) Enable(net.IP, []net.IP) error  { return platform.ErrUnsupported }
func (darwinKillSwitch) Disable() error                 { return nil }
func (darwinKillSwitch) IsEnabled() bool                { return false }
func (darwinKillSwitch) RefreshAPIIPs([]net.IP) error   { return nil }

// M2: real pf kill switch (spec §8.4).
func newKillSwitch() (KillSwitch, error) { return darwinKillSwitch{}, nil }

// VerifyKillSwitch is the darwin half of the free function the daemon calls.
// M2: verify the pf anchor. For now there is no kill switch, so nothing to verify.
func VerifyKillSwitch() error { return nil }

// clearLeftoverKillSwitch: nothing to clear on macOS yet (M2).
func clearLeftoverKillSwitch() {}
```

`tunnel_darwin.go` provides a `darwinTunnel` whose methods return `platform.ErrUnsupported` (M1 replaces `newTunnel` with the netstack tunnel), and `router_darwin.go` a `darwinRouter` likewise (M2).

- [ ] **Step 4: macOS-only stub test**

`internal/vpn/tunnel_darwin_test.go`:

```go
//go:build darwin

package vpn

import (
	"errors"
	"net"
	"testing"

	"github.com/YourDoritos/pvpn/internal/platform"
)

func TestDarwinStubsUnsupported(t *testing.T) {
	ks, _ := newKillSwitch()
	if err := ks.Enable(net.IPv4(1, 2, 3, 4), nil); !errors.Is(err, platform.ErrUnsupported) {
		t.Fatalf("killswitch.Enable = %v, want ErrUnsupported", err)
	}
	if _, err := newTunnel("wireguard", nil); err != nil {
		// newTunnel may succeed and defer the error to Up(); assert Up instead.
		t.Fatalf("newTunnel err = %v", err)
	}
}
```

(Adjust to whether the darwin `newTunnel` returns an error eagerly or at `Up`; make the assertion match the stub you wrote.)

- [ ] **Step 5: Rewire `Connection`**

Change fields:

```go
wg         Tunnel     // was *WireGuardManager
stealthMgr Tunnel     // was *stealth.StealthManager
routes     Router     // was *RouteManager
ks         KillSwitch // was *linuxKillSwitch
```

In `doConnect`, replace the two protocol branches' concrete construction with the constructor + unified config. Keep the stealth-port fetch; build one `*TunnelConfig`:

```go
tun, err := newTunnel(protocol, c.onLog)
if err != nil { return err }
cfg := &TunnelConfig{
	PrivateKey: kp.WireGuardPrivateKey,
	PublicKey:  ps.X25519PublicKey,
	Address:    DefaultVPNAddress,
	Protocol:   protocol,
}
if protocol == "stealth" {
	cfg.ServerIP = ps.EntryIP
	cfg.Port = stealthPort
} else {
	cfg.Endpoint = fmt.Sprintf("%s:51820", ps.EntryIP)
}
if err := tun.Up(cfg); err != nil { ... }
// store tun in c.wg or c.stealthMgr (keep both fields, or unify to one c.tunnel field)
tunnelName := tun.InterfaceName()
tunnelIfIndex := tun.IfIndex()
```

Replace `NewKillSwitch()` (290, 543) with `newKillSwitch()`; `ks.Enable(serverIP, apiIPs)` stays unchanged (interface matches). Replace the inline `exec.Command("nft","delete",...)` block at 326 with `clearLeftoverKillSwitch()` (removing the `os/exec` import from `connection.go` if now unused). `VerifyKillSwitch()` remains a free-function call in the daemon (Task 9) — no change needed in `connection.go`.

**Mandatory edit — `Connection.Stats()` (connection.go ~1069–1078):** today this destructures the stealth manager's four-value `Stats()` (`rx, tx, hs, err := sm.Stats()`) and builds a `PeerStats` inline. Once the tunnel fields are the `Tunnel` interface (whose `Stats()` returns `(*PeerStats, error)`), that no longer compiles — rewrite it to `return <tunnel>.Stats()`. This is behaviour-preserving: the `stealthTunnel` adapter (Step 2) now does exactly the rx/tx/hs→`PeerStats` translation this code did inline. Also confirm `SetKillSwitch` compiles against the interfaces.

> If unifying `c.wg`/`c.stealthMgr` into a single `c.tunnel Tunnel` is clean given the smart-fallback logic, prefer it; otherwise keep both fields, each typed `Tunnel`.

- [ ] **Step 6: Verify darwin builds `internal/vpn`**

Run: `GOOS=darwin GOARCH=arm64 go build ./internal/vpn 2>&1 | head`
Expected: **no output** (success) — the turning point for the vpn package.

- [ ] **Step 7: Linux build + full suite green (behaviour unchanged)**

Run: `go build ./... && go vet ./... && go test ./... && go test -race ./internal/vpn/...`
Expected: PASS. Adjust only construction in any test that built the concrete managers directly; never change assertions.

- [ ] **Step 8: Commit**

```bash
git add internal/vpn/wireguard.go internal/vpn/killswitch.go internal/vpn/routes.go internal/vpn/tunnel_linux.go internal/vpn/tunnel_darwin.go internal/vpn/router_linux.go internal/vpn/router_darwin.go internal/vpn/killswitch_ctor_linux.go internal/vpn/killswitch_ctor_darwin.go internal/vpn/clearks_linux.go internal/vpn/tunnel_darwin_test.go internal/vpn/connection.go
git commit -m "refactor(vpn): per-OS tunnel/router/killswitch seams; Connection uses interfaces; darwin builds"
```

---

## Task 9: Daemon network/sleep monitors behind per-OS constructors (flips `internal/daemon` + `cmd` darwin-green)

`daemon.go` stores `d.netMon *networkMonitor` / `d.sleepMon *sleepMonitor` (constructed at 144/150) and calls the free function `vpn.VerifyKillSwitch()` at line 653. `netmon.go` uses netlink subscriptions; `sleep.go` uses logind over D-Bus — both the daemon's only Linux-only files. Tag them Linux, introduce a `netEvents` interface, give darwin no-op monitors, and ensure the darwin socket path is selected. (`vpn.VerifyKillSwitch` already has a darwin half from Task 8, so line 653 compiles on darwin.)

**Files:**
- Modify: `internal/daemon/daemon.go` (field types; construction at 144/150)
- Modify: `internal/daemon/netmon.go`, `internal/daemon/sleep.go` — add `//go:build linux`
- Create: `internal/daemon/netevents.go`, `internal/daemon/netevents_darwin.go`
- Modify: `cmd/pvpnd/main.go` if it selects the socket path (per Task 5 Step 5)

- [ ] **Step 1: Define the interface (shared)**

`internal/daemon/netevents.go`:

```go
package daemon

// netEvents is a running monitor that can be stopped. Network-change and
// wake callbacks are wired at construction (per-OS).
type netEvents interface{ Stop() }
```

- [ ] **Step 2: Tag the Linux monitors; make constructors return `netEvents`**

Add `//go:build linux` to `netmon.go` and `sleep.go`. Change `newNetworkMonitor(onChange func()) *networkMonitor` → return `netEvents` (the concrete `*networkMonitor` already has `Stop()`); same for `newSleepMonitor`. Change `daemon.go` fields to `netMon netEvents` / `sleepMon netEvents`.

- [ ] **Step 3: Darwin no-op monitors**

`internal/daemon/netevents_darwin.go`:

```go
//go:build darwin

package daemon

// M2: implement macOS network-change (PF_ROUTE) and wake (clock-jump)
// detection (spec §8.5).
type noopEvents struct{}

func (noopEvents) Stop() {}

func newNetworkMonitor(onChange func()) netEvents { return noopEvents{} }
func newSleepMonitor(onWake func()) netEvents     { return noopEvents{} }
```

- [ ] **Step 4: Darwin socket path**

Ensure the IPC socket path the daemon opens (`cmd/pvpnd/main.go` ~line 130, `ipc.SocketPath` / `PVPN_SOCKET` override) resolves to `/var/run/pvpn/pvpn.sock` on darwin per Task 5 Step 5. On Linux the value is unchanged.

- [ ] **Step 5: Verify darwin builds the whole module (non-test)**

Run: `GOOS=darwin GOARCH=arm64 go build ./... 2>&1 | head`
Expected: **no output** (success) across all packages and `cmd/*`.

- [ ] **Step 6: Linux build + full suite green**

Run: `go build ./... && go vet ./... && go test ./...`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/daemon/daemon.go internal/daemon/netmon.go internal/daemon/sleep.go internal/daemon/netevents.go internal/daemon/netevents_darwin.go cmd/pvpnd/main.go
git commit -m "refactor(daemon): network/sleep monitors behind netEvents; darwin no-op + socket path"
```

---

## Task 10: Darwin green end-to-end — test renames, vet, and the macOS CI job

Make `go test ./...` compile and pass on darwin by giving Linux-only test files the `_linux_test.go` suffix, confirm `GOOS=darwin go vet ./...` is clean, and add the `build-macos` CI job so the invariant is enforced from now on.

**Files:**
- Rename: Linux-only test files → `*_linux_test.go`
- Modify: `.github/workflows/ci.yml`

- [ ] **Step 1: Find tests that only compile on Linux**

Run: `GOOS=darwin GOARCH=arm64 go vet ./... 2>&1 | head -40`
Failures point at test files referencing netlink/`unix.*`/Linux-only helpers (e.g. `routes_netns_test.go`, `killswitch_test.go`, any `*_test.go` using `netlink`). List them.

- [ ] **Step 2: Rename each to `_linux_test.go`**

For every such file: `git mv internal/vpn/killswitch_test.go internal/vpn/killswitch_linux_test.go` (and add `//go:build linux` as the first line for clarity). Do NOT move OS-agnostic tests. `tunnel_darwin_test.go` stays darwin-only. After each rename, run `go test ./...` (Linux) to confirm the test still runs on Linux.

- [ ] **Step 3: Darwin build + vet + test-compile all clean**

```bash
GOOS=darwin GOARCH=arm64 go build ./...
GOOS=darwin GOARCH=arm64 go vet ./...
GOOS=darwin GOARCH=arm64 go test ./...
```
Expected: build and vet succeed; `go test` on a Linux host **compiles** the darwin test binaries (it cannot run them). Native execution happens on the `macos-latest` runner in Step 5.

- [ ] **Step 4: Add the macOS CI job**

In `.github/workflows/ci.yml`, add a `build-macos` job mirroring the existing `build` job but `runs-on: macos-latest`, with steps: checkout@v7, setup-go@v7 (`go-version-file: go.mod`, `cache: true`), `go build ./...`, `go vet ./...`, `go test ./...`, `go test -race ./...`. Keep `go mod tidy`, golangci-lint and govulncheck on the Linux `build` job only (OS-independent). Example:

```yaml
  build-macos:
    runs-on: macos-latest
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@v7
        with:
          go-version-file: go.mod
          cache: true
      - name: Build
        run: go build ./...
      - name: Vet
        run: go vet ./...
      - name: Test
        run: go test ./...
      - name: Race tests
        run: go test -race ./...
```

- [ ] **Step 5: Final verification on Linux**

Run: `go build ./... && go vet ./... && go test ./... && go test -race ./...`
Expected: PASS, identical to pre-M0.

- [ ] **Step 6: Commit**

```bash
git add -A
git commit -m "ci(macos): run build/vet/test on macos-latest; tag Linux-only tests"
```

- [ ] **Step 7: Push and confirm CI is green on both runners**

```bash
git push -u origin feat/m0-platform-layer
```
Watch GitHub Actions: both `build` (ubuntu) and `build-macos` must be green. If `macos-latest` surfaces a runtime failure the local `GOOS=darwin` compile could not catch (e.g. a test that runs real behaviour), fix it in a follow-up commit on this branch; use @superpowers-extended-cc:systematic-debugging if the cause is unclear.

---

## Done criteria for M0

- `go build ./... && go vet ./... && go test ./... && go test -race ./...` pass on **both** `ubuntu-latest` and `macos-latest` in CI.
- No change to any existing Linux test assertion (only construction, the three permitted test edits in Task 6, file renames in Task 10, and new tests changed).
- `connection.go` no longer imports `netlink`; `internal/vpn`, `internal/daemon`, `internal/stealth` all compile on darwin.
- Every darwin stub carries an `// M1:`/`// M2:` comment naming its successor.
- No new third-party dependency was added.
