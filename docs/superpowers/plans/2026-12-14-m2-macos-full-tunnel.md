# M2: macOS Full Tunnel — Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers-extended-cc:subagent-driven-development (if subagents available) or superpowers-extended-cc:executing-plans to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make `--mode tunnel` work natively on macOS — a real utun WireGuard/Stealth tunnel with PF_ROUTE routing, `scutil` DNS, IPv6-leak blocking, a `pfctl` kill switch, network-change/wake handling, conflict detection and crash cleanup — by replacing the M0 darwin `ErrUnsupported` stubs with real implementations, while leaving proxy mode and every Linux behaviour byte-for-byte unchanged.

**Architecture:** The OS-neutral orchestration in `internal/vpn/connection.go` (`doConnect` → kill-switch step 0, sysctl, `newTunnel`, `newRouter`, local agent, `dnsBackend.SetDNS`, API-IP refresh, port forwarding) and `teardown` already drive everything through the per-OS seams `newTunnel`/`newRouter`/`newKillSwitch`/`newSysctlHardener`/`network.DetectBackend`/`ForceCleanup`/`WritePrebootKillSwitch`/`LoadPinnedAPIIPs`, and the daemon drives network/wake events through `newNetworkMonitor`/`newSleepMonitor`. M2 fills in the darwin side of each seam only; `connection.go` and `daemon.go` keep working as-is, with a single additive no-op-on-Linux call added to `daemon.go` for the macOS boot-marker kill-switch re-apply. The bulk of the logic is isolated into **pure functions** (pf ruleset text, `scutil` command text, PF_ROUTE message builders, default-gateway parser, wake-gap detector, route-event trigger predicate, conflicting-utun detector, kill-switch persistence file layout) which are unit-tested on the macOS CI runner with no root and no Proton account; the thin device-touching shells (create utun, write routes, apply `scutil`/`pfctl`) are gated behind the §13 G2/G3 manual verification that Patrick runs on a real Mac.

**Tech Stack:** Go 1.26 (darwin/arm64 + darwin/amd64); `golang.zx2c4.com/wireguard` (`device`, `tun`, `conn`, `stealth.TLSBind`); `golang.org/x/net/route` (PF_ROUTE message build/parse — already a direct dep); `golang.org/x/sys/unix` (AF_ROUTE socket, RTM/RTF/RTAX constants, `Sysctl`); macOS `ifconfig`, `scutil`, `pfctl`, `pf` anchor `com.apple/250.pvpn`. No cgo.

---

## File structure

Every file M2 creates or modifies. Everything is darwin-tagged (`//go:build darwin`), a darwin-only new file, or strictly additive; the one shared edit (`daemon.go`) calls a function that is a compiled no-op on Linux.

**New (darwin-only):**
- `internal/vpn/killswitch_darwin.go` — `buildPFRules` (pure pf ruleset generator, mirrors `buildRules`) **and** `darwinKillSwitch` (pfctl anchor apply/flush, `-E`/`-X` token, kill non-tunnel states).
- `internal/vpn/killswitch_darwin_test.go` — pf golden/string tests (mirror `killswitch_linux_test.go`).
- `internal/network/scutil_darwin.go` — `buildScutilSet`/`buildScutilRemove` (pure command-text) **and** `scutilBackend` (`network.DNSBackend` via `scutil`).
- `internal/network/scutil_darwin_test.go` — scutil command-text golden tests.
- `internal/network/detect_darwin.go` — darwin `DetectBackend` returning `scutilBackend`.
- `internal/vpn/routebuild_darwin.go` — pure PF_ROUTE `*route.RouteMessage` builders + `parseDefaultGateway` (RIB → gw+ifindex).
- `internal/vpn/routebuild_darwin_test.go` — builder Marshal + gateway-parse unit tests.
- `internal/vpn/conflict_darwin.go` — `conflictingUtun` (pure: parsed RIB → name of a foreign utun carrying a default-covering route).
- `internal/vpn/conflict_darwin_test.go` — conflict-detector unit tests (canned RIB).
- `internal/daemon/netevents_darwin_test.go` — wake-gap, route-event predicate, buffer-dispatch unit tests + Start/Stop smoke test.
- `internal/vpn/preboot_darwin_test.go` — kill-switch persistence (marker + `api-ips.txt`) unit tests.
- `internal/vpn/reapplyks_darwin.go` / `internal/vpn/reapplyks_linux.go` — per-OS `ReapplyKillSwitchIfPersisted()` (darwin: re-apply pf from marker at daemon start; linux: no-op).

**Modified (darwin-only files):**
- `internal/vpn/tunnel_darwin.go` — replace stub with the utun tunnel (`tun.CreateTUN("utun", mtu)`, ifconfig address, reuse `buildNetstackIpc`/`b64ToHex`, conflict guard).
- `internal/vpn/router_darwin.go` — replace stub with the PF_ROUTE router (`Up`/`Down`/`RefreshLAN`=gateway-follow).
- `internal/vpn/killswitch_ctor_darwin.go` — `newKillSwitch`/`VerifyKillSwitch`/`clearLeftoverKillSwitch` wired to `darwinKillSwitch`/anchor.
- `internal/vpn/preboot_darwin.go` — real marker + `api-ips.txt` persistence (no `preboot.nft`, no launchd early-boot).
- `internal/vpn/cleanup_darwin.go` — real `ForceCleanup` (routes + scutil keys + conditional pf flush) and `CleanupIfNoTunnel`.
- `internal/vpn/tunnel_darwin_test.go` — delete the now-false `TestDarwinStubsUnsupported` (Enable/Up no longer return `ErrUnsupported`).
- `internal/daemon/netevents_darwin.go` — real `newNetworkMonitor` (PF_ROUTE reader) + `newSleepMonitor` (clock-jump) + the pure helpers.

**Modified (shared / Linux-touching — each kept zero-behaviour-change on Linux):**
- `internal/network/detect.go` — add `//go:build linux` (unchanged content; was previously untagged and wrongly returned the `/etc/resolv.conf` backend on darwin).
- `internal/daemon/daemon.go` — add one line `vpn.ReapplyKillSwitchIfPersisted()` in `Run` (no-op on Linux).
- `internal/config/paths_darwin.go` — (Task 14, flagged/optional) flip `osDefaultConnectionMode` from `"proxy"` to `"tunnel"`.

**Unchanged on purpose (documented, no edit):**
- `internal/vpn/sysctl_darwin.go` — stays a no-op. Per spec §6.2 `TLSBind.SetMark` is a darwin no-op and the §8.2 host route to the server prevents loops, so there is no ARP/rp_filter equivalent to set (YAGNI).
- `internal/vpn/defaultroute_darwin.go` — already real (M1); `hasDefaultRoute` is reused by the new router/gateway parser, not rewritten.

**Docs / tracking:**
- `todo.md`, `README.md` — M2 status and the documented macOS boot-window kill-switch gap (§8.4); edited in Task 15.

**Interface note (read before coding):** the live `Tunnel`/`Router`/`KillSwitch` interfaces are the concrete ones in `internal/vpn/tunnel.go`, NOT the idealised ones in spec §6.2. Specifically `KillSwitch` is `Enable(serverIP net.IP, apiIPs []net.IP) error` / `Disable` / `IsEnabled` / `RefreshAPIIPs`, verification is the free function `VerifyKillSwitch() error`, and `Tunnel` additionally has `Close()` and `IfIndex()`. Implement to the real signatures; do not introduce `KillSwitchConfig`/`NetEvents.Start`.

---

## Phase A — pure functions (host-unit-testable now, no root, run on the `macos-latest` CI job)

Each Phase A task is testability class **(a)**: real TDD (failing test → run → implement → pass → commit). All tests are darwin-tagged and run in the existing `macos-latest` CI job (`go test ./...`) and on Patrick's dev host, with no root, no device, no Proton account.

## Task 1: pf kill-switch ruleset generator (`buildPFRules`)

**Spec:** §8.4 (ruleset mirrors `buildRules`), §12, §13 (G3 context). Mirror the Linux golden-test style in `internal/vpn/killswitch_linux_test.go`.

**Files:**
- Create: `internal/vpn/killswitch_darwin.go` (this task: constants + `buildPFRules` only; the `darwinKillSwitch` struct is added in Task 7)
- Create: `internal/vpn/killswitch_darwin_test.go`

**Context:** The pf anchor `com.apple/250.pvpn` is loaded with `pfctl -a com.apple/250.pvpn -f -`. Apple's stock `/etc/pf.conf` already contains `anchor "com.apple/*"`, so our rules take effect without editing any system file (D7). pf is last-match-wins unless a rule has `quick`; the kill switch therefore uses `quick` pass rules followed by a terminal `block drop out quick all`. Allow-list mirrors `buildRules`: lo0, the tunnel interface (only once known — omit when empty, like Linux's `oifname` tolerating an absent interface), the Proton server IP, each pinned API IP, the three RFC-1918 LAN ranges, DHCP (udp 67/68) and DHCPv6 (udp to `fe80::/10` ports 546/547), then block everything else (v4 and v6). There is deliberately **no established-state exemption** (mirrors pVPN F-2).

**Steps:**
- [ ] **Step 1 (failing tests):** Create `internal/vpn/killswitch_darwin_test.go` (`//go:build darwin`, `package vpn`). Mirror the assertions in `killswitch_linux_test.go`:
  ```go
  //go:build darwin

  package vpn

  import (
  	"net"
  	"strings"
  	"testing"
  )

  func TestBuildPFRules_ContainsServerIP(t *testing.T) {
  	r := buildPFRules(net.ParseIP("203.0.113.42"), nil, "utun4")
  	if !strings.Contains(r, "to 203.0.113.42") {
  		t.Errorf("ruleset does not pass to server IP:\n%s", r)
  	}
  }

  func TestBuildPFRules_AllowsLoopbackAndTunnel(t *testing.T) {
  	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
  	if !strings.Contains(r, "pass out quick on lo0 all") {
  		t.Errorf("missing lo0 pass:\n%s", r)
  	}
  	if !strings.Contains(r, "pass out quick on utun4 all") {
  		t.Errorf("missing tunnel pass:\n%s", r)
  	}
  }

  func TestBuildPFRules_OmitsTunnelWhenUnknown(t *testing.T) {
  	// Step 0 of the connect flow applies the kill switch BEFORE the utun
  	// exists; referencing an absent interface in `on <if>` makes pfctl
  	// error "unknown interface", so the tunnel pass is omitted until the
  	// name is known (spec §6.2 two-phase Enable).
  	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "")
  	if strings.Contains(r, " on utun") {
  		t.Errorf("tunnel pass must be absent when tunnelIf is empty:\n%s", r)
  	}
  }

  func TestBuildPFRules_AllowsAPIIPs(t *testing.T) {
  	ips := []net.IP{net.ParseIP("185.159.159.148"), net.ParseIP("185.159.158.10")}
  	r := buildPFRules(net.ParseIP("1.2.3.4"), ips, "utun4")
  	for _, ip := range ips {
  		if !strings.Contains(r, "to "+ip.String()) {
  			t.Errorf("missing pinned API IP %s:\n%s", ip, r)
  		}
  	}
  }

  func TestBuildPFRules_AllowsRFC1918(t *testing.T) {
  	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
  	for _, c := range []string{"to 10.0.0.0/8", "to 172.16.0.0/12", "to 192.168.0.0/16"} {
  		if !strings.Contains(r, c) {
  			t.Errorf("missing LAN rule %q:\n%s", c, r)
  		}
  	}
  }

  func TestBuildPFRules_AllowsDHCP(t *testing.T) {
  	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
  	if !strings.Contains(r, "proto udp from any to any port { 67, 68 }") {
  		t.Errorf("missing DHCPv4:\n%s", r)
  	}
  	if !strings.Contains(r, "fe80::/10 port { 546, 547 }") {
  		t.Errorf("missing DHCPv6:\n%s", r)
  	}
  }

  func TestBuildPFRules_TerminalBlock(t *testing.T) {
  	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
  	if !strings.Contains(r, "block drop out quick all") {
  		t.Errorf("missing terminal block:\n%s", r)
  	}
  	// F-2 guard: no broad established/keep-state exemption.
  	if strings.Contains(r, "keep state") || strings.Contains(r, "established") {
  		t.Errorf("ruleset must have no established/keep-state exemption (F-2):\n%s", r)
  	}
  }

  func TestBuildPFRules_StableAcrossServerIPs(t *testing.T) {
  	strip := func(s, ip string) string {
  		var out []string
  		for _, l := range strings.Split(s, "\n") {
  			if strings.Contains(l, "to "+ip) {
  				continue
  			}
  			out = append(out, l)
  		}
  		return strings.Join(out, "\n")
  	}
  	a := buildPFRules(net.ParseIP("10.11.12.13"), nil, "utun4")
  	b := buildPFRules(net.ParseIP("203.0.113.254"), nil, "utun4")
  	if strip(a, "10.11.12.13") != strip(b, "203.0.113.254") {
  		t.Error("ruleset structure must differ only in the server-IP line")
  	}
  }
  ```
- [ ] **Step 2 (run, expect FAIL):** `go test ./internal/vpn/ -run TestBuildPFRules` → expect `undefined: buildPFRules` (compile failure).
- [ ] **Step 3 (implement):** Create `internal/vpn/killswitch_darwin.go` (`//go:build darwin`, `package vpn`):
  ```go
  //go:build darwin

  package vpn

  import (
  	"fmt"
  	"net"
  	"strings"
  )

  // pfAnchor is the pf anchor the macOS kill switch loads its rules into.
  // Apple's stock /etc/pf.conf already evaluates `anchor "com.apple/*"`, so
  // no system file is edited (spec D7). The numeric prefix orders it among
  // Apple's own sub-anchors.
  const pfAnchor = "com.apple/250.pvpn"

  // buildPFRules renders the kill-switch ruleset loaded into the pf anchor
  // with `pfctl -a <pfAnchor> -f -`. It mirrors the nftables output chain in
  // buildRules (spec §8.4): pass lo0, the tunnel interface (once known), the
  // Proton server IP, each pinned API IP, RFC-1918 LAN, DHCP/DHCPv6, then
  // block all else v4+v6. pf is last-match-wins, so every pass carries
  // `quick` and the terminal rule is `block drop out quick all`.
  //
  // tunnelIf is "" during connect step 0 (before the utun exists); the
  // tunnel pass is omitted then, because `on <if>` for an absent interface
  // makes pfctl error. KillSwitch.Enable is called again with the real name
  // once the tunnel is up (spec §6.2), which re-renders with the pass present.
  //
  // There is deliberately NO established/keep-state exemption (pVPN F-2):
  // sockets that predate the kill switch must not keep flowing over the real
  // NIC. In-tunnel return traffic is covered by `pass out quick on <utun>`.
  func buildPFRules(serverIP net.IP, apiIPs []net.IP, tunnelIf string) string {
  	var b strings.Builder
  	b.WriteString("# pVPN macOS kill switch — loaded into anchor " + pfAnchor + "\n")
  	b.WriteString("# Generated by pvpnd; mirrors the Linux nftables output chain.\n")
  	b.WriteString("pass out quick on lo0 all\n")
  	if tunnelIf != "" {
  		fmt.Fprintf(&b, "pass out quick on %s all\n", tunnelIf)
  	}
  	if v4 := serverIP.To4(); v4 != nil {
  		fmt.Fprintf(&b, "pass out quick inet from any to %s\n", v4.String())
  	}
  	for _, ip := range apiIPs {
  		if v4 := ip.To4(); v4 != nil {
  			fmt.Fprintf(&b, "pass out quick inet from any to %s\n", v4.String())
  		}
  	}
  	b.WriteString("pass out quick inet from any to 10.0.0.0/8\n")
  	b.WriteString("pass out quick inet from any to 172.16.0.0/12\n")
  	b.WriteString("pass out quick inet from any to 192.168.0.0/16\n")
  	b.WriteString("pass out quick inet proto udp from any to any port { 67, 68 }\n")
  	b.WriteString("pass out quick inet6 proto udp from any to fe80::/10 port { 546, 547 }\n")
  	b.WriteString("block drop out quick all\n")
  	return b.String()
  }
  ```
- [ ] **Step 4 (run, expect PASS):** `go test ./internal/vpn/ -run TestBuildPFRules` → `ok`.
- [ ] **Step 5 (gates + commit):** `gofmt -l internal/vpn/killswitch_darwin.go internal/vpn/killswitch_darwin_test.go` (no output), `GOOS=darwin go vet ./internal/vpn/`, `GOOS=linux go build ./...` (Linux untouched). Commit: `feat(m2): pf kill-switch ruleset generator (pure, golden-tested)`.

---

## Task 2: `scutil` DNS command-text generators

**Spec:** §8.3 (scutil command text is a pure function with unit tests; D6).

**Files:**
- Create: `internal/network/scutil_darwin.go` (this task: pure `buildScutilSet`/`buildScutilRemove` only; the `scutilBackend` struct is added in Task 8)
- Create: `internal/network/scutil_darwin_test.go`

**Context:** macOS DNS is set by piping a small script to `scutil` on stdin. The daemon writes `State:/Network/Service/pvpn/IPv4` (with `OverridePrimary = 1`, the tunnel address `10.2.0.2`, mask `255.255.255.255`, router `10.2.0.1`, the utun interface name) so the pvpn service becomes the primary service, and `State:/Network/Service/pvpn/DNS` (`ServerAddresses` = `10.2.0.1` or the custom DNS). Removing both keys restores the prior resolver; a reboot clears them automatically. The generator is pure; the actual pipe to `scutil` is Task 8 (device-gated, G2).

**Steps:**
- [ ] **Step 1 (failing tests):** Create `internal/network/scutil_darwin_test.go` (`//go:build darwin`, `package network`):
  ```go
  //go:build darwin

  package network

  import (
  	"net"
  	"strings"
  	"testing"
  )

  func TestBuildScutilSet(t *testing.T) {
  	s := buildScutilSet("utun4", "10.2.0.2", []net.IP{net.ParseIP("10.2.0.1")})
  	for _, want := range []string{
  		"d.add Addresses * 10.2.0.2",
  		"d.add SubnetMasks * 255.255.255.255",
  		"d.add Router 10.2.0.1",
  		"d.add InterfaceName utun4",
  		"d.add OverridePrimary # 1",
  		"set State:/Network/Service/pvpn/IPv4",
  		"d.add ServerAddresses * 10.2.0.1",
  		"set State:/Network/Service/pvpn/DNS",
  	} {
  		if !strings.Contains(s, want) {
  			t.Errorf("scutil set script missing %q:\n%s", want, s)
  		}
  	}
  }

  func TestBuildScutilSet_MultipleDNS(t *testing.T) {
  	s := buildScutilSet("utun4", "10.2.0.2",
  		[]net.IP{net.ParseIP("10.2.0.1"), net.ParseIP("9.9.9.9")})
  	if !strings.Contains(s, "d.add ServerAddresses * 10.2.0.1 9.9.9.9") {
  		t.Errorf("multiple DNS servers must be space-joined:\n%s", s)
  	}
  }

  func TestBuildScutilRemove(t *testing.T) {
  	s := buildScutilRemove()
  	for _, want := range []string{
  		"remove State:/Network/Service/pvpn/IPv4",
  		"remove State:/Network/Service/pvpn/DNS",
  	} {
  		if !strings.Contains(s, want) {
  			t.Errorf("scutil remove script missing %q:\n%s", want, s)
  		}
  	}
  }
  ```
- [ ] **Step 2 (run, expect FAIL):** `go test ./internal/network/ -run TestBuildScutil` → `undefined: buildScutilSet`.
- [ ] **Step 3 (implement):** Create `internal/network/scutil_darwin.go` (`//go:build darwin`, `package network`):
  ```go
  //go:build darwin

  package network

  import (
  	"fmt"
  	"net"
  	"strings"
  )

  // scutilServiceIPv4 / scutilServiceDNS are the dynamic-store keys the pvpn
  // service occupies. Making pvpn the primary service (OverridePrimary=1)
  // with its own resolver makes the tunnel DNS the DEFAULT resolver rather
  // than a scoped one (spec §8.3). The keys live in memory only and vanish
  // on reboot or crash (spec D6), so there is no persisted state to restore.
  const (
  	scutilServiceIPv4 = "State:/Network/Service/pvpn/IPv4"
  	scutilServiceDNS  = "State:/Network/Service/pvpn/DNS"
  )

  // buildScutilSet renders the script piped to `scutil` on stdin to install
  // the pvpn IPv4 + DNS dictionaries. ifName is the utun interface, tunnelV4
  // the tunnel's own address (10.2.0.2), dns the in-tunnel resolver(s).
  func buildScutilSet(ifName, tunnelV4 string, dns []net.IP) string {
  	addrs := make([]string, 0, len(dns))
  	for _, ip := range dns {
  		addrs = append(addrs, ip.String())
  	}
  	var b strings.Builder
  	b.WriteString("open\n")
  	b.WriteString("d.init\n")
  	fmt.Fprintf(&b, "d.add Addresses * %s\n", tunnelV4)
  	b.WriteString("d.add SubnetMasks * 255.255.255.255\n")
  	b.WriteString("d.add Router 10.2.0.1\n")
  	fmt.Fprintf(&b, "d.add InterfaceName %s\n", ifName)
  	b.WriteString("d.add OverridePrimary # 1\n")
  	fmt.Fprintf(&b, "set %s\n", scutilServiceIPv4)
  	b.WriteString("d.init\n")
  	fmt.Fprintf(&b, "d.add ServerAddresses * %s\n", strings.Join(addrs, " "))
  	fmt.Fprintf(&b, "set %s\n", scutilServiceDNS)
  	b.WriteString("quit\n")
  	return b.String()
  }

  // buildScutilRemove renders the script that removes both pvpn keys,
  // restoring the previous resolver (spec §8.3).
  func buildScutilRemove() string {
  	var b strings.Builder
  	b.WriteString("open\n")
  	fmt.Fprintf(&b, "remove %s\n", scutilServiceIPv4)
  	fmt.Fprintf(&b, "remove %s\n", scutilServiceDNS)
  	b.WriteString("quit\n")
  	return b.String()
  }
  ```
- [ ] **Step 4 (run, expect PASS):** `go test ./internal/network/ -run TestBuildScutil` → `ok`.
- [ ] **Step 5 (gates + commit):** `gofmt -l`, `GOOS=darwin go vet ./internal/network/`, `GOOS=linux go build ./...`. Commit: `feat(m2): scutil DNS command-text generators (pure, golden-tested)`.

---

## Task 3: PF_ROUTE message builders + default-gateway parser

**Spec:** §8.2 (route-message builders are pure functions with unit tests; `golang.org/x/net/route`).

**Files:**
- Create: `internal/vpn/routebuild_darwin.go`
- Create: `internal/vpn/routebuild_darwin_test.go`

**Context:** `golang.org/x/net/route` builds a `*route.RouteMessage` whose `.Marshal()` yields the bytes written to an `AF_ROUTE` socket (verified present: `route.go:87`). `Addrs` is a slice indexed by `unix.RTAX_*` (DST=0, GATEWAY=1, NETMASK=2). M2 needs, per §8.2: (2) a host route to the Proton server IP via the *recorded old gateway*; (3) `0.0.0.0/1` and `128.0.0.0/1` via the utun interface (interface route, gateway = `route.LinkAddr{Index: utunIdx}`); (4) IPv6 `::/1` and `8000::/1` as **reject** routes (`RTF_REJECT`). Builders take `rtmType` (`unix.RTM_ADD` / `unix.RTM_DELETE`) so `Down()` removes exactly what `Up()` added. `parseDefaultGateway` reuses the RIB-dump approach already proven in `defaultroute_darwin.go:hasDefaultRoute`, but returns the gateway IP + ifindex. These are pure/host-testable (Marshal needs no root; reading the RIB read-only needs no root); writing the socket is device-gated (Task 9, G2).

**Steps:**
- [ ] **Step 1 (failing tests):** Create `internal/vpn/routebuild_darwin_test.go` (`//go:build darwin`, `package vpn`):
  ```go
  //go:build darwin

  package vpn

  import (
  	"net"
  	"testing"

  	"golang.org/x/net/route"
  	"golang.org/x/sys/unix"
  )

  func TestHostRouteMsg_MarshalsWithGateway(t *testing.T) {
  	m := hostRouteMsg(unix.RTM_ADD, net.ParseIP("203.0.113.5"), net.ParseIP("192.168.1.1"), 1)
  	if m.Type != unix.RTM_ADD {
  		t.Fatalf("type = %d, want RTM_ADD", m.Type)
  	}
  	if m.Flags&unix.RTF_GATEWAY == 0 || m.Flags&unix.RTF_HOST == 0 || m.Flags&unix.RTF_UP == 0 {
  		t.Fatalf("flags missing UP|GATEWAY|HOST: %x", m.Flags)
  	}
  	if _, ok := m.Addrs[unix.RTAX_GATEWAY].(*route.Inet4Addr); !ok {
  		t.Fatal("gateway addr not Inet4Addr")
  	}
  	if b, err := m.Marshal(); err != nil || len(b) == 0 {
  		t.Fatalf("Marshal = %d bytes, err=%v", len(b), err)
  	}
  }

  func TestIfaceRouteMsg_MarshalsViaInterface(t *testing.T) {
  	_, n, _ := net.ParseCIDR("0.0.0.0/1")
  	m := ifaceRouteMsg(unix.RTM_ADD, n.IP, n.Mask, 7)
  	if _, ok := m.Addrs[unix.RTAX_GATEWAY].(*route.LinkAddr); !ok {
  		t.Fatal("interface route gateway must be a LinkAddr")
  	}
  	if la := m.Addrs[unix.RTAX_GATEWAY].(*route.LinkAddr); la.Index != 7 {
  		t.Fatalf("link index = %d, want 7", la.Index)
  	}
  	if b, err := m.Marshal(); err != nil || len(b) == 0 {
  		t.Fatalf("Marshal = %d bytes, err=%v", len(b), err)
  	}
  }

  func TestV6RejectMsg_HasRejectFlag(t *testing.T) {
  	_, n, _ := net.ParseCIDR("::/1")
  	m := v6RejectMsg(unix.RTM_ADD, n.IP, n.Mask)
  	if m.Flags&unix.RTF_REJECT == 0 {
  		t.Fatalf("flags missing RTF_REJECT: %x", m.Flags)
  	}
  	if _, ok := m.Addrs[unix.RTAX_DST].(*route.Inet6Addr); !ok {
  		t.Fatal("v6 dst not Inet6Addr")
  	}
  	if b, err := m.Marshal(); err != nil || len(b) == 0 {
  		t.Fatalf("Marshal = %d bytes, err=%v", len(b), err)
  	}
  }

  func TestTunnelRoutePlan_ShapeAndReversibility(t *testing.T) {
  	p := tunnelRoutePlan(net.ParseIP("203.0.113.5"), net.ParseIP("192.168.1.1"), 7)
  	// 1 host route + 2 v4 split-defaults + 2 v6 rejects = 5.
  	if len(p) != 5 {
  		t.Fatalf("plan has %d messages, want 5", len(p))
  	}
  	for _, m := range p {
  		if m.Type != unix.RTM_ADD {
  			t.Fatalf("plan message type = %d, want RTM_ADD", m.Type)
  		}
  		if _, err := m.Marshal(); err != nil {
  			t.Fatalf("plan message does not marshal: %v", err)
  		}
  	}
  }

  func TestParseDefaultGateway_LiveReadOnly(t *testing.T) {
  	// Read-only RIB dump; needs no root. Skip in sandboxes with no default.
  	if !hasDefaultRoute() {
  		t.Skip("no default route on host")
  	}
  	gw, idx, ok := parseDefaultGateway()
  	if !ok {
  		t.Fatal("hasDefaultRoute() true but parseDefaultGateway() !ok")
  	}
  	if gw == nil || gw.To4() == nil {
  		t.Fatalf("gateway = %v, want an IPv4 address", gw)
  	}
  	if idx <= 0 {
  		t.Fatalf("ifindex = %d, want > 0", idx)
  	}
  }
  ```
- [ ] **Step 2 (run, expect FAIL):** `go test ./internal/vpn/ -run 'RouteMsg|RoutePlan|DefaultGateway'` → undefined symbols.
- [ ] **Step 3 (implement):** Create `internal/vpn/routebuild_darwin.go` (`//go:build darwin`, `package vpn`). Helpers convert `net.IP`→`[4]byte`/`[16]byte` and `net.IPMask`→addr form; `Addrs` sized `unix.RTAX_MAX`. Key bodies:
  ```go
  //go:build darwin

  package vpn

  import (
  	"net"

  	"golang.org/x/net/route"
  	"golang.org/x/sys/unix"
  )

  func to4(ip net.IP) [4]byte   { var a [4]byte; if v := ip.To4(); v != nil { copy(a[:], v) }; return a }
  func to16(ip net.IP) [16]byte { var a [16]byte; if v := ip.To16(); v != nil { copy(a[:], v) }; return a }

  // hostRouteMsg builds a /32 host route to dst via the gateway gw on the
  // physical interface (ifIndex). Used for the Proton server IP so the
  // WireGuard/Stealth outer transport reaches the endpoint over the real
  // NIC and not back through the tunnel (spec §8.2 step 2).
  func hostRouteMsg(rtmType int, dst, gw net.IP, ifIndex int) *route.RouteMessage {
  	addrs := make([]route.Addr, unix.RTAX_MAX)
  	addrs[unix.RTAX_DST] = &route.Inet4Addr{IP: to4(dst)}
  	addrs[unix.RTAX_GATEWAY] = &route.Inet4Addr{IP: to4(gw)}
  	addrs[unix.RTAX_NETMASK] = &route.Inet4Addr{IP: [4]byte{255, 255, 255, 255}}
  	return &route.RouteMessage{
  		Version: unix.RTM_VERSION,
  		Type:    rtmType,
  		Flags:   unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_HOST | unix.RTF_STATIC,
  		Index:   ifIndex,
  		Seq:     1,
  		Addrs:   addrs,
  	}
  }

  // ifaceRouteMsg builds a route for dst/mask out the utun interface
  // (gateway = the interface itself). Used for 0.0.0.0/1 and 128.0.0.0/1,
  // which cover the whole v4 space at a longer prefix than the real default
  // route, so they win without deleting it (spec §8.2 step 3).
  func ifaceRouteMsg(rtmType int, dst net.IP, mask net.IPMask, ifIndex int) *route.RouteMessage {
  	addrs := make([]route.Addr, unix.RTAX_MAX)
  	addrs[unix.RTAX_DST] = &route.Inet4Addr{IP: to4(dst)}
  	addrs[unix.RTAX_GATEWAY] = &route.LinkAddr{Index: ifIndex}
  	addrs[unix.RTAX_NETMASK] = &route.Inet4Addr{IP: to4(net.IP(mask))}
  	return &route.RouteMessage{
  		Version: unix.RTM_VERSION,
  		Type:    rtmType,
  		Flags:   unix.RTF_UP | unix.RTF_STATIC,
  		Index:   ifIndex,
  		Seq:     1,
  		Addrs:   addrs,
  	}
  }

  // v6RejectMsg builds an IPv6 reject route for dst/mask so no IPv6 leaves
  // outside the tunnel (the tunnel is v4-only; spec §8.2 step 4). ::/1 and
  // 8000::/1 cover the whole v6 space at a longer prefix than ::/0.
  func v6RejectMsg(rtmType int, dst net.IP, mask net.IPMask) *route.RouteMessage {
  	addrs := make([]route.Addr, unix.RTAX_MAX)
  	addrs[unix.RTAX_DST] = &route.Inet6Addr{IP: to16(dst)}
  	addrs[unix.RTAX_NETMASK] = &route.Inet6Addr{IP: to16(net.IP(mask))}
  	return &route.RouteMessage{
  		Version: unix.RTM_VERSION,
  		Type:    rtmType,
  		Flags:   unix.RTF_UP | unix.RTF_REJECT | unix.RTF_STATIC,
  		Seq:     1,
  		Addrs:   addrs,
  	}
  }

  // tunnelRoutePlan returns the ordered RTM_ADD messages for a full-tunnel
  // bring-up: the server host route via the old gateway, the two v4
  // split-default interface routes, and the two v6 reject routes. Down()
  // re-issues the same set with RTM_DELETE (see router_darwin.go).
  func tunnelRoutePlan(serverIP, oldGW net.IP, utunIdx int) []*route.RouteMessage {
  	v4 := func(cidr string) (net.IP, net.IPMask) { _, n, _ := net.ParseCIDR(cidr); return n.IP, n.Mask }
  	v6 := v4
  	d1, m1 := v4("0.0.0.0/1")
  	d2, m2 := v4("128.0.0.0/1")
  	d3, m3 := v6("::/1")
  	d4, m4 := v6("8000::/1")
  	return []*route.RouteMessage{
  		hostRouteMsg(unix.RTM_ADD, serverIP, oldGW, 0),
  		ifaceRouteMsg(unix.RTM_ADD, d1, m1, utunIdx),
  		ifaceRouteMsg(unix.RTM_ADD, d2, m2, utunIdx),
  		v6RejectMsg(unix.RTM_ADD, d3, m3),
  		v6RejectMsg(unix.RTM_ADD, d4, m4),
  	}
  }

  // parseDefaultGateway dumps the routing table (read-only, no root) and
  // returns the IPv4 default gateway and the ifindex it points out of. It is
  // the companion of hasDefaultRoute (defaultroute_darwin.go) — same RIB
  // walk, but it extracts RTAX_GATEWAY + the message Index.
  func parseDefaultGateway() (gw net.IP, ifIndex int, ok bool) {
  	rib, err := route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
  	if err != nil {
  		return nil, 0, false
  	}
  	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
  	if err != nil {
  		return nil, 0, false
  	}
  	for _, m := range msgs {
  		rm, isRoute := m.(*route.RouteMessage)
  		if !isRoute {
  			continue
  		}
  		if rm.Flags&unix.RTF_UP == 0 || rm.Flags&unix.RTF_GATEWAY == 0 {
  			continue
  		}
  		if len(rm.Addrs) <= unix.RTAX_GATEWAY {
  			continue
  		}
  		dst, dok := rm.Addrs[unix.RTAX_DST].(*route.Inet4Addr)
  		if !dok || dst.IP != [4]byte{} {
  			continue // not the default route
  		}
  		if g, gok := rm.Addrs[unix.RTAX_GATEWAY].(*route.Inet4Addr); gok {
  			return net.IPv4(g.IP[0], g.IP[1], g.IP[2], g.IP[3]), rm.Index, true
  		}
  	}
  	return nil, 0, false
  }
  ```
  (Note: do not re-declare `to4`/`to16` if a later task needs them elsewhere — they live here, darwin-only.)
- [ ] **Step 4 (run, expect PASS):** `go test ./internal/vpn/ -run 'RouteMsg|RoutePlan|DefaultGateway'` → `ok`.
- [ ] **Step 5 (gates + commit):** `gofmt -l`, `GOOS=darwin go vet ./internal/vpn/`, `GOOS=linux go build ./...`. Commit: `feat(m2): PF_ROUTE message builders + default-gateway parser (pure)`.

---

## Task 4: network-change trigger predicate, buffer dispatcher, and wake-gap detector

**Spec:** §8.5 (PF_ROUTE reader filters RTM_ADD/DELETE/IFINFO/NEWADDR, ignores own `rtm_pid`, debounces; wake-gap logic is pure/host-testable).

**Files:**
- Create: `internal/daemon/netevents_darwin_test.go` (pure tests here; Start/Stop smoke added in Task 11)
- Modify: `internal/daemon/netevents_darwin.go` (add pure helpers now; the socket loops come in Task 11)

**Context:** `golang.org/x/net/route` parses an AF_ROUTE buffer into typed messages: `*route.RouteMessage` (RTM_ADD/DELETE, carries `.ID` = sender pid), `*route.InterfaceMessage` (RTM_IFINFO), `*route.InterfaceAddrMessage` (RTM_NEWADDR/DELADDR). The pure logic: given one parsed message and the daemon's own pid, decide whether it should trigger `onNetworkChange` (route edits we made ourselves — matching our pid — must be ignored to avoid a loop; interface/addr changes always count). The buffer dispatcher parses a raw read and calls a kick callback once if any message qualifies. The wake detector compares wall-clock vs monotonic elapsed between ticks: a gap over 30s means the machine slept.

**Steps:**
- [ ] **Step 1 (failing tests):** Create `internal/daemon/netevents_darwin_test.go` (`//go:build darwin`, `package daemon`):
  ```go
  //go:build darwin

  package daemon

  import (
  	"testing"
  	"time"

  	"golang.org/x/net/route"
  	"golang.org/x/sys/unix"
  )

  func TestWakeGapExceeded(t *testing.T) {
  	if !wakeGapExceeded(65*time.Second, 5*time.Second, 30*time.Second) {
  		t.Error("65s wall vs 5s mono must exceed a 30s threshold")
  	}
  	if wakeGapExceeded(6*time.Second, 5*time.Second, 30*time.Second) {
  		t.Error("normal 1s drift must not be read as a wake")
  	}
  	if wakeGapExceeded(5*time.Second, 6*time.Second, 30*time.Second) {
  		t.Error("negative gap (clock went backwards) must not trigger")
  	}
  }

  func TestShouldTriggerRouteEvent(t *testing.T) {
  	const ownPID = 4242
  	// Our own route edit: ignore.
  	own := &route.RouteMessage{Type: unix.RTM_ADD, ID: uintptr(ownPID)}
  	if shouldTriggerRouteEvent(own, ownPID) {
  		t.Error("route edits from our own pid must be ignored")
  	}
  	// A foreign route change: trigger.
  	foreign := &route.RouteMessage{Type: unix.RTM_DELETE, ID: uintptr(ownPID + 1)}
  	if !shouldTriggerRouteEvent(foreign, ownPID) {
  		t.Error("foreign RTM_DELETE must trigger")
  	}
  	// Link up/down and addr changes always trigger.
  	if !shouldTriggerRouteEvent(&route.InterfaceMessage{Type: unix.RTM_IFINFO}, ownPID) {
  		t.Error("RTM_IFINFO must trigger")
  	}
  	if !shouldTriggerRouteEvent(&route.InterfaceAddrMessage{Type: unix.RTM_NEWADDR}, ownPID) {
  		t.Error("RTM_NEWADDR must trigger")
  	}
  }

  func TestDispatchRouteBuf_KicksOnForeignEvent(t *testing.T) {
  	m := &route.RouteMessage{
  		Version: unix.RTM_VERSION, Type: unix.RTM_DELETE, ID: 999, Seq: 1,
  		Addrs: make([]route.Addr, unix.RTAX_MAX),
  	}
  	buf, err := m.Marshal()
  	if err != nil {
  		t.Fatalf("marshal: %v", err)
  	}
  	kicked := false
  	dispatchRouteBuf(buf, 1, func() { kicked = true })
  	if !kicked {
  		t.Error("a foreign route message in the buffer must kick onChange")
  	}
  }
  ```
- [ ] **Step 2 (run, expect FAIL):** `go test ./internal/daemon/ -run 'WakeGap|ShouldTriggerRouteEvent|DispatchRouteBuf'` → undefined symbols.
- [ ] **Step 3 (implement):** Edit `internal/daemon/netevents_darwin.go` — keep the two constructor stubs returning `noopEvents{}` for now (Task 11 replaces them), add the pure helpers:
  ```go
  //go:build darwin

  package daemon

  import (
  	"time"

  	"golang.org/x/net/route"
  	"golang.org/x/sys/unix"
  )

  // wakeThreshold: a wall-vs-monotonic gap larger than this between 5s ticks
  // means the machine slept (spec §8.5). No cgo.
  const wakeThreshold = 30 * time.Second

  // wakeGapExceeded reports whether wall-clock elapsed outran monotonic
  // elapsed by more than threshold (i.e. the process was frozen/suspended).
  func wakeGapExceeded(wallDelta, monoDelta, threshold time.Duration) bool {
  	return wallDelta-monoDelta > threshold
  }

  // shouldTriggerRouteEvent decides whether one parsed PF_ROUTE message is a
  // real external network change worth a reconnect check. Route edits whose
  // sender pid is our own are our own route churn and must be ignored to
  // avoid a feedback loop (spec §8.5); interface and address changes always
  // count.
  func shouldTriggerRouteEvent(m route.Message, ownPID int) bool {
  	switch v := m.(type) {
  	case *route.RouteMessage:
  		if v.Type != unix.RTM_ADD && v.Type != unix.RTM_DELETE {
  			return false
  		}
  		return v.ID != uintptr(ownPID)
  	case *route.InterfaceMessage: // RTM_IFINFO
  		return true
  	case *route.InterfaceAddrMessage: // RTM_NEWADDR / RTM_DELADDR
  		return true
  	default:
  		return false
  	}
  }

  // dispatchRouteBuf parses a raw AF_ROUTE read and calls kick once if any
  // message qualifies under shouldTriggerRouteEvent. Parse errors are
  // ignored (a partial/foreign message is not worth failing the loop).
  func dispatchRouteBuf(buf []byte, ownPID int, kick func()) {
  	msgs, err := route.ParseRIB(route.RIBTypeRoute, buf)
  	if err != nil {
  		return
  	}
  	for _, m := range msgs {
  		if shouldTriggerRouteEvent(m, ownPID) {
  			kick()
  			return
  		}
  	}
  }
  ```
- [ ] **Step 4 (run, expect PASS):** `go test ./internal/daemon/ -run 'WakeGap|ShouldTriggerRouteEvent|DispatchRouteBuf'` → `ok`.
- [ ] **Step 5 (gates + commit):** `gofmt -l`, `GOOS=darwin go vet ./internal/daemon/`, `GOOS=linux go build ./...` (the still-noop constructors keep Linux + darwin building). Commit: `feat(m2): darwin net-event predicate, dispatcher, wake-gap (pure)`.

---

## Task 5: conflicting-utun detector

**Spec:** §8.6 (refuse connect if another utun carries a default-covering route), §12.

**Files:**
- Create: `internal/vpn/conflict_darwin.go`
- Create: `internal/vpn/conflict_darwin_test.go`

**Context:** Before a tunnel connect, if any *other* `utun` interface already carries a route that covers the default (`0.0.0.0/0`, or a `0.0.0.0/1` split-default), another VPN (the Proton app, Tailscale exit node, etc.) is active and M2 must refuse rather than fight it. The detection is pure over a parsed RIB: walk route messages, find ones whose gateway/output is a `utunN` (by resolving the message `Index` to a name) other than our own, whose destination is `0.0.0.0` with a /0 or /1 mask. The RIB fetch wrapper is thin; the decision over parsed messages is the unit-tested core.

**Steps:**
- [ ] **Step 1 (failing tests):** Create `internal/vpn/conflict_darwin_test.go` (`//go:build darwin`, `package vpn`). Test `classifyConflict`, which takes an already-parsed, name-resolved view so it needs no live table:
  ```go
  //go:build darwin

  package vpn

  import "testing"

  func TestClassifyConflict(t *testing.T) {
  	// A foreign utun carrying a split-default -> conflict.
  	rs := []routeView{
  		{ifName: "utun9", dstZero: true, prefixLen: 1},
  	}
  	if got := classifyConflict(rs, "utun4"); got != "utun9" {
  		t.Errorf("classifyConflict = %q, want utun9", got)
  	}
  	// Our own utun does not count.
  	rs = []routeView{{ifName: "utun4", dstZero: true, prefixLen: 0}}
  	if got := classifyConflict(rs, "utun4"); got != "" {
  		t.Errorf("own utun must not conflict, got %q", got)
  	}
  	// A physical default route does not count (only utun* VPNs do).
  	rs = []routeView{{ifName: "en0", dstZero: true, prefixLen: 0}}
  	if got := classifyConflict(rs, "utun4"); got != "" {
  		t.Errorf("physical default must not conflict, got %q", got)
  	}
  	// A foreign utun host route (not default-covering) does not count.
  	rs = []routeView{{ifName: "utun9", dstZero: false, prefixLen: 32}}
  	if got := classifyConflict(rs, "utun4"); got != "" {
  		t.Errorf("non-default utun route must not conflict, got %q", got)
  	}
  }
  ```
- [ ] **Step 2 (run, expect FAIL):** `go test ./internal/vpn/ -run TestClassifyConflict` → undefined.
- [ ] **Step 3 (implement):** Create `internal/vpn/conflict_darwin.go` (`//go:build darwin`, `package vpn`):
  ```go
  //go:build darwin

  package vpn

  import (
  	"net"
  	"strings"

  	"golang.org/x/net/route"
  	"golang.org/x/sys/unix"
  )

  // routeView is the handful of fields classifyConflict needs about one
  // route, so the decision is pure and testable without a live table.
  type routeView struct {
  	ifName    string
  	dstZero   bool // destination is 0.0.0.0
  	prefixLen int  // 0 or 1 => covers the default
  }

  // classifyConflict returns the name of a foreign utun interface that is
  // carrying a default-covering route (another active VPN), or "" if none.
  // Our own ownUtun is excluded (spec §8.6).
  func classifyConflict(rs []routeView, ownUtun string) string {
  	for _, r := range rs {
  		if !strings.HasPrefix(r.ifName, "utun") || r.ifName == ownUtun {
  			continue
  		}
  		if r.dstZero && (r.prefixLen == 0 || r.prefixLen == 1) {
  			return r.ifName
  		}
  	}
  	return ""
  }

  // conflictingUtun dumps the live routing table (read-only) and reports a
  // foreign utun carrying a default-covering route, "" if none. ownUtun is
  // the interface we are about to use ("" before it exists). Device-adjacent
  // but root-free; the decision core (classifyConflict) is unit-tested.
  func conflictingUtun(ownUtun string) string {
  	rib, err := route.FetchRIB(unix.AF_INET, route.RIBTypeRoute, 0)
  	if err != nil {
  		return ""
  	}
  	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
  	if err != nil {
  		return ""
  	}
  	var views []routeView
  	for _, m := range msgs {
  		rm, ok := m.(*route.RouteMessage)
  		if !ok || rm.Flags&unix.RTF_UP == 0 || len(rm.Addrs) == 0 {
  			continue
  		}
  		dst, ok := rm.Addrs[unix.RTAX_DST].(*route.Inet4Addr)
  		if !ok {
  			continue
  		}
  		iface, _ := net.InterfaceByIndex(rm.Index)
  		name := ""
  		if iface != nil {
  			name = iface.Name
  		}
  		plen := 0
  		if len(rm.Addrs) > unix.RTAX_NETMASK {
  			if mask, ok := rm.Addrs[unix.RTAX_NETMASK].(*route.Inet4Addr); ok {
  				ones, _ := net.IPMask(mask.IP[:]).Size()
  				plen = ones
  			}
  		}
  		views = append(views, routeView{ifName: name, dstZero: dst.IP == [4]byte{}, prefixLen: plen})
  	}
  	return classifyConflict(views, ownUtun)
  }
  ```
- [ ] **Step 4 (run, expect PASS):** `go test ./internal/vpn/ -run TestClassifyConflict` → `ok`.
- [ ] **Step 5 (gates + commit):** `gofmt -l`, `GOOS=darwin go vet ./internal/vpn/`, `GOOS=linux go build ./...`. Commit: `feat(m2): conflicting-utun detector (pure classifier + live scan)`.

---

## Task 6: darwin kill-switch persistence (marker + `api-ips.txt`)

**Spec:** §8.4 persistence (D11): enabling writes `killswitch.state` + `api-ips.txt` in the data dir; disabling removes the marker; `LoadPinnedAPIIPs` reads it at start. macOS has **no** `preboot.nft` and no early-boot unit.

**Files:**
- Modify: `internal/vpn/preboot_darwin.go` (replace the no-op stubs with real file persistence)
- Create: `internal/vpn/preboot_darwin_test.go`

**Context:** On Linux, `WritePrebootKillSwitch`/`ClearPrebootKillSwitch`/`LoadPinnedAPIIPs` (preboot.go, linux-tagged) write `preboot.nft` + `killswitch.state` + `api-ips.txt`. The shared `doConnect` calls `WritePrebootKillSwitch(serverIP, ips)` (step 5) and `LoadPinnedAPIIPs` runs at daemon start (`daemon.go:139`). M2 keeps the **same function names** (the platform seam) so no shared code changes, but the darwin bodies write only the marker and `api-ips.txt` (no nft file, no fsync-heavy preboot semantics needed). Paths are package vars initialised from `config.DataDir()` so the unit test can redirect them to `t.TempDir()`.

**Steps:**
- [ ] **Step 1 (failing tests):** Create `internal/vpn/preboot_darwin_test.go` (`//go:build darwin`, `package vpn`):
  ```go
  //go:build darwin

  package vpn

  import (
  	"net"
  	"os"
  	"path/filepath"
  	"testing"
  )

  func redirectKSPaths(t *testing.T) {
  	t.Helper()
  	dir := t.TempDir()
  	oldM, oldA := ksMarkerPath, ksAPIIPsPath
  	ksMarkerPath = filepath.Join(dir, "killswitch.state")
  	ksAPIIPsPath = filepath.Join(dir, "api-ips.txt")
  	t.Cleanup(func() { ksMarkerPath, ksAPIIPsPath = oldM, oldA })
  }

  func TestDarwinKSPersistence_RoundTrip(t *testing.T) {
  	redirectKSPaths(t)
  	ips := []net.IP{net.ParseIP("185.159.159.148"), net.ParseIP("185.159.158.10")}
  	if err := WritePrebootKillSwitch(net.ParseIP("1.2.3.4"), ips); err != nil {
  		t.Fatalf("write: %v", err)
  	}
  	if !killSwitchMarkerExists() {
  		t.Fatal("marker should exist after write")
  	}
  	got := LoadPinnedAPIIPs()
  	if len(got) != 2 || got[0] != "185.159.159.148" {
  		t.Fatalf("LoadPinnedAPIIPs = %v, want the two IPs", got)
  	}
  	if err := ClearPrebootKillSwitch(); err != nil {
  		t.Fatalf("clear: %v", err)
  	}
  	if killSwitchMarkerExists() {
  		t.Fatal("marker should be gone after clear")
  	}
  }

  func TestDarwinKSPersistence_LoadMissingIsEmpty(t *testing.T) {
  	redirectKSPaths(t)
  	if got := LoadPinnedAPIIPs(); len(got) != 0 {
  		t.Fatalf("LoadPinnedAPIIPs on fresh dir = %v, want empty", got)
  	}
  	if _, err := os.Stat(ksAPIIPsPath); !os.IsNotExist(err) {
  		t.Fatal("no api-ips file should exist yet")
  	}
  }
  ```
- [ ] **Step 2 (run, expect FAIL):** `go test ./internal/vpn/ -run TestDarwinKSPersistence` → undefined (`ksMarkerPath`, `killSwitchMarkerExists`, …).
- [ ] **Step 3 (implement):** Replace `internal/vpn/preboot_darwin.go`:
  ```go
  //go:build darwin

  package vpn

  import (
  	"bufio"
  	"fmt"
  	"net"
  	"os"
  	"path/filepath"
  	"strings"

  	"github.com/YourDoritos/pvpn/internal/config"
  )

  // macOS kill-switch persistence (spec D11, §8.4). Unlike Linux there is no
  // preboot.nft and no early-boot unit: the marker + pinned API IPs let
  // pvpnd re-apply the pf rules itself at startup (see reapplyks_darwin.go).
  // Paths are vars so tests can redirect them to a temp dir.
  var (
  	ksMarkerPath = filepath.Join(config.DataDir(), "killswitch.state")
  	ksAPIIPsPath = filepath.Join(config.DataDir(), "api-ips.txt")
  )

  // WritePrebootKillSwitch persists the kill-switch marker and the pinned
  // Proton API IPs. Named to match the Linux seam the shared connect flow
  // calls; on macOS it writes no nft ruleset.
  func WritePrebootKillSwitch(serverIP net.IP, apiIPs []net.IP) error {
  	if err := os.MkdirAll(config.DataDir(), 0o750); err != nil {
  		return fmt.Errorf("create data dir: %w", err)
  	}
  	var b strings.Builder
  	b.WriteString("# pVPN pinned Proton API IPs (macOS). Rewritten on each connect.\n")
  	for _, ip := range apiIPs {
  		if v4 := ip.To4(); v4 != nil {
  			b.WriteString(v4.String())
  			b.WriteByte('\n')
  		}
  	}
  	if err := os.WriteFile(ksAPIIPsPath, []byte(b.String()), 0o640); err != nil {
  		return fmt.Errorf("write %s: %w", ksAPIIPsPath, err)
  	}
  	f, err := os.OpenFile(ksMarkerPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
  	if err != nil {
  		return fmt.Errorf("create %s: %w", ksMarkerPath, err)
  	}
  	return f.Close()
  }

  // ClearPrebootKillSwitch removes the marker so a restart does not re-apply
  // the kill switch. api-ips.txt is kept (harmless without the marker).
  func ClearPrebootKillSwitch() error {
  	if err := os.Remove(ksMarkerPath); err != nil && !os.IsNotExist(err) {
  		return fmt.Errorf("remove %s: %w", ksMarkerPath, err)
  	}
  	return nil
  }

  // killSwitchMarkerExists reports whether the kill switch was active at the
  // last connect (used by ForceCleanup and the startup re-apply).
  func killSwitchMarkerExists() bool {
  	_, err := os.Stat(ksMarkerPath)
  	return err == nil
  }

  // LoadPinnedAPIIPs reads the persisted API IPs (empty on first run).
  func LoadPinnedAPIIPs() []string {
  	f, err := os.Open(ksAPIIPsPath)
  	if err != nil {
  		return nil
  	}
  	defer f.Close()
  	var ips []string
  	s := bufio.NewScanner(f)
  	for s.Scan() {
  		line := strings.TrimSpace(s.Text())
  		if line == "" || strings.HasPrefix(line, "#") {
  			continue
  		}
  		if ip := net.ParseIP(line); ip != nil {
  			ips = append(ips, ip.String())
  		}
  	}
  	return ips
  }
  ```
- [ ] **Step 4 (run, expect PASS):** `go test ./internal/vpn/ -run TestDarwinKSPersistence` → `ok`.
- [ ] **Step 5 (gates + commit):** `gofmt -l`, `GOOS=darwin go vet ./internal/vpn/`, `GOOS=linux go build ./...` (Linux preboot.go untouched). Commit: `feat(m2): darwin kill-switch persistence (marker + api-ips.txt)`.

---

## Phase B — device-gated integration + wiring (G2/G3, manual verification)

Each Phase B task is testability class **(b)**. The pure cores they consume are already green from Phase A. Because these touch a real utun, the routing table, `scutil`, `pfctl`, a live AF_ROUTE socket and a Proton session, they **cannot** be asserted automatically in CI or on the dev host without root + a Proton account. Each lists the exact `go build`/`go vet`/lint commands that MUST stay green, a **manual verification procedure** Patrick runs on a Mac, and the matching **§13 gate**. Do NOT write automated tests that assert device success; where a hermetic smoke test is possible (constructor returns non-nil, Start/Stop does not panic, a decision branch with no device), add that and nothing more.

## Task 7: pf kill switch — `darwinKillSwitch` + `VerifyKillSwitch` + `clearLeftoverKillSwitch`

**Spec:** §8.4, §13 **G3**. Depends on Task 1 (`buildPFRules`, `pfAnchor`) and Task 6 (persistence).

**Files:**
- Modify: `internal/vpn/killswitch_darwin.go` (add the `darwinKillSwitch` type + pfctl exec; keep `buildPFRules`)
- Modify: `internal/vpn/killswitch_ctor_darwin.go` (`newKillSwitch`, `VerifyKillSwitch`, `clearLeftoverKillSwitch`)
- Modify: `internal/vpn/tunnel_darwin_test.go` (delete the kill-switch half of `TestDarwinStubsUnsupported`; see Task 10 for the tunnel half — coordinate so the file ends valid)

**Implementation shape (device-gated — no automated success assertion):**
- `type darwinKillSwitch struct { enabled bool; token string; tunnelIf string; lastServerIP net.IP; lastAPIIPs []net.IP }` satisfying the live `KillSwitch` interface (`Enable(serverIP net.IP, apiIPs []net.IP) error`, `Disable() error`, `IsEnabled() bool`, `RefreshAPIIPs(ips []net.IP) error`).
- `Enable`:
  1. `Disable()` first (idempotent swap, like Linux).
  2. `ruleset := buildPFRules(serverIP, apiIPs, ks.tunnelIf)` (`tunnelIf` is `""` on the step-0 call, set on the second call — store it between calls via `RefreshAPIIPs`/a setter, OR accept that `connection.go` calls `Enable` twice: once at step 0 with no interface and once after `Tunnel.Up`. Since the live interface signature has no `TunnelIf`, obtain the utun name for the second apply from the connection: **design decision** — the simplest zero-shared-change path is for the darwin kill switch to discover the current pvpn utun from the routing/interface table is unreliable, so instead have `RefreshAPIIPs` (which `doConnect` calls once the tunnel is up at step 5) re-render with the tunnel interface. Record the interface name by scanning for the utun that now carries our `0.0.0.0/1` route — but cleaner: the kill switch does not strictly need the tunnel-interface pass rule, because all tunnelled egress already matches `pass out quick inet from any to <server>` + the LAN/DNS passes and the in-tunnel traffic exits via the utun whose packets are the encrypted flows to `<server>` (already allowed). **Resolved approach:** render with `tunnelIf == ""` always on macOS; the encrypted WireGuard/Stealth packets to the server are permitted by the server-IP pass, and in-tunnel application traffic is encapsulated so it never appears as a separate egress to pf. Document this in a code comment and confirm it in the G3 manual check (if a leak is observed, add the utun pass by resolving the name from `Tunnel.InterfaceName()` passed via a darwin-only setter). This keeps the two-phase `Enable` calls both valid without a shared-interface change.)
  3. Pipe `ruleset` to `pfctl -a <pfAnchor> -f -` (`cmd.Stdin = strings.NewReader(ruleset)`).
  4. `pfctl -E` and capture the token from its stderr line `Token : <n>`; store it so `Disable` can `pfctl -X <token>` without disabling pf for other users (D7).
  5. **Kill pre-existing non-tunnel states** (F-2 parity): after the rules load, flush stale states so sockets opened before the kill switch cannot keep flowing — e.g. `pfctl -k 0.0.0.0/0 -k 0.0.0.0/0` scoped to exclude the server IP, or iterate `pfctl -s states` and `pfctl -k` per non-allowed peer. G3 validates the exact method on the current macOS.
  6. `WritePrebootKillSwitch(serverIP, apiIPs)` (Task 6) and set `ks.enabled = true`.
- `Disable`: `pfctl -a <pfAnchor> -F all` (flush anchor), `pfctl -X <token>` if a token is held, `ClearPrebootKillSwitch()`, `ks.enabled = false`.
- `IsEnabled`: return `ks.enabled`.
- `RefreshAPIIPs(ips)`: if enabled, re-render + reload the anchor with the new API IPs (mirrors Linux adding to the reconnect set); rewrite `api-ips.txt`.
- `newKillSwitch()`: verify `pfctl` is on `PATH` (`exec.LookPath`); return `&darwinKillSwitch{}`.
- `VerifyKillSwitch()` (free function, daemon calls it post-connect at `daemon.go:687`): `pfctl -a <pfAnchor> -sr` and assert the output contains `block drop out quick all`; error loudly otherwise (mirrors the Linux F-11 guard).
- `clearLeftoverKillSwitch()`: `pfctl -a <pfAnchor> -F all` (best-effort) + `ClearPrebootKillSwitch()` — mirrors `clearks_linux.go`.

**Steps:**
- [ ] **Step 1:** Delete the kill-switch assertion in `tunnel_darwin_test.go` (the `ks.Enable(...) != ErrUnsupported` block); leave the file compiling (Task 10 removes the tunnel half — if doing Task 7 first, delete only the KS lines and keep the tunnel lines until Task 10, or delete the whole test now and note Task 10 no longer touches it). Prefer: delete the whole `TestDarwinStubsUnsupported` now and remove the obsolete-test step from Task 10.
- [ ] **Step 2:** Implement `darwinKillSwitch` + helpers per the shape above, with full doc comments explaining the no-`tunnelIf`-pass rationale and the F-2 state-kill.
- [ ] **Step 3 (build/vet/lint gates — MUST pass):**
  - `GOOS=darwin GOARCH=arm64 go build ./... && GOOS=darwin GOARCH=arm64 go vet ./...` → clean.
  - `GOOS=darwin GOARCH=amd64 go build ./...` → clean.
  - `GOOS=linux go build ./... && GOOS=linux go vet ./...` → clean (Linux untouched).
  - `go test ./internal/vpn/` on the dev host (darwin) → the Phase-A pure tests still pass; no new device test added.
  - `gofmt -l internal/vpn/` (no output); `golangci-lint run` (v2.12.2) clean.
- [ ] **Step 4 (manual verification — G3, Patrick on a real Mac, as root):**
  1. `sudo pvpnd` running; `pvpnctl connect --mode tunnel` with `killswitch = true` in config.
  2. `sudo pfctl -a com.apple/250.pvpn -sr` shows the pass allow-list + `block drop out quick all`.
  3. `sudo pfctl -s info` shows pf enabled; note the reference token is held (a later `Disable` releases it, not disabling pf globally).
  4. Start a `curl https://example.com &` download, then `pvpnctl disconnect` is NOT the test; instead pull Wi-Fi / drop the tunnel and confirm the in-flight non-tunnel connection stops (F-2 / state-kill works).
  5. Confirm reconnection and cert refresh still work while blocked (the pinned API IPs are passed).
  6. `pvpnctl disconnect` → `sudo pfctl -a com.apple/250.pvpn -sr` is empty and the token is released.
  - **Gate G3** (§13): if the anchor/token/state-kill do not behave as above on the current macOS, fall back to a dedicated anchor added by the installer to `/etc/pf.conf` (backing up the original) — record the outcome in the PR.
- [ ] **Step 5 (commit):** `feat(m2): pf kill switch via pfctl anchor com.apple/250.pvpn (G3)`.

---

## Task 8: `scutil` DNS backend + darwin `DetectBackend`

**Spec:** §8.3, §13 **G2**. Depends on Task 2 (`buildScutilSet`/`buildScutilRemove`).

**Files:**
- Modify: `internal/network/scutil_darwin.go` (add `scutilBackend` implementing `DNSBackend`)
- Create: `internal/network/detect_darwin.go`
- Modify: `internal/network/detect.go` (add `//go:build linux` — content unchanged)

**Context:** `daemon.go:595` calls `network.DetectBackend()` only when `mode != "proxy"`, and `connection.go:508` calls `dnsBackend.SetDNS(tunnelIfIndex, dnsServers)` / `teardown` calls `RevertDNS(ifIndex)`. Today `detect.go` is untagged and on darwin falls through to the `/etc/resolv.conf` `DirectBackend` — wrong for macOS. Tagging `detect.go` linux and adding `detect_darwin.go` fixes it with zero Linux change (`direct.go`/`nm.go`/`resolved.go` still compile on darwin as harmless dead code — all their exported identifiers satisfy the `DNSBackend` interface so no `unused` lint fires).

**Implementation shape (device-gated):**
- `type scutilBackend struct{}`; `Name() string { return "scutil (dynamic store)" }`.
- `SetDNS(ifIndex int, servers []net.IP) error`: resolve the interface name from `ifIndex` via `net.InterfaceByIndex`; `script := buildScutilSet(ifName, "10.2.0.2", servers)`; pipe to `scutil` (`cmd.Stdin = strings.NewReader(script)`); return a clear error on failure. (`10.2.0.2` is `DefaultVPNAddress` without the mask; define a small const or trim `vpn.DefaultVPNAddress` — keep it local to avoid an import cycle, since `network` must not import `vpn`.)
- `RevertDNS(ifIndex int) error`: pipe `buildScutilRemove()` to `scutil`; idempotent (safe after a crash — it just removes keys that may already be gone).
- `detect_darwin.go`: `func DetectBackend() (DNSBackend, error) { return &scutilBackend{}, nil }`.

**Steps:**
- [ ] **Step 1:** Add `//go:build linux` as the first line of `internal/network/detect.go` (nothing else changes).
- [ ] **Step 2:** Add `scutilBackend` to `scutil_darwin.go` and create `detect_darwin.go`.
- [ ] **Step 3 (build/vet/lint gates — MUST pass):** `GOOS=darwin go build ./... && GOOS=darwin go vet ./...`; `GOOS=linux go build ./... && GOOS=linux go vet ./... && go test ./internal/network/` (Linux DNS tests unchanged); `gofmt -l`; `golangci-lint run` clean (confirm no `unused` on the now-darwin-dead direct/nm/resolved).
- [ ] **Step 4 (manual verification — G2, Patrick on a real Mac):**
  1. `pvpnctl connect --mode tunnel`.
  2. `scutil --dns` lists the pvpn resolver (`10.2.0.1`) **first** (default, not scoped).
  3. `dig example.com` with no `@server` uses `10.2.0.1` (observe NetShield/Proton resolution; a blocked-domain test resolves to `0.0.0.0` when NetShield is on).
  4. `pvpnctl disconnect` → `scutil --dns` shows the previous resolver restored; `scutil` has no `State:/Network/Service/pvpn/*` keys.
  5. Hard-kill `pvpnd` mid-connection, restart, confirm `ForceCleanup` (Task 12) removed the keys.
  - **Gate G2** (§13): also confirm a root launchd daemon reaches `10.2.0.1`/LAN with no macOS Local Network prompt; if the resolver does not become default, adjust the `scutil` keys (e.g. `OverridePrimary`, `PrimaryRank`) per G2.
- [ ] **Step 5 (commit):** `feat(m2): scutil DNS backend + darwin DetectBackend (G2)`.

---

## Task 9: darwin router over PF_ROUTE

**Spec:** §8.2, §13 **G2**. Depends on Task 3 (builders + `parseDefaultGateway`).

**Files:**
- Modify: `internal/vpn/router_darwin.go` (replace the stub)

**Context:** `connection.go:469` does `routes := newRouter(c.onLog); routes.Up(tunnelName, serverIP)` and `teardown` calls `routes.Down()`; the network-change handler calls `RefreshLANSnapshot()` → `routes.RefreshLAN()`. The live `Router` interface is `Up(tunnelIf string, serverIP net.IP) error` / `Down() error` / `RefreshLAN()`.

**Implementation shape (device-gated):**
- `type darwinRouter struct { onLog func(string); serverIP net.IP; oldGW net.IP; oldGWIdx int; utunIdx int; added []*route.RouteMessage }`.
- A private `writeRoute(m *route.RouteMessage) error` that opens (or reuses) an `AF_ROUTE` socket (`unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)`), `b, _ := m.Marshal()`, `unix.Write(fd, b)`; swallow `EEXIST` on add and `ESRCH` on delete (idempotent).
- `Up(tunnelIf, serverIP)`:
  1. `gw, idx, ok := parseDefaultGateway()` → record `oldGW`, `oldGWIdx` (if `!ok`, return an error — no network).
  2. Resolve `utunIdx` from `tunnelIf` via `net.InterfaceByName`.
  3. `plan := tunnelRoutePlan(serverIP, gw, utunIdx)`; write each; append to `r.added`.
- `Down()`: for each recorded add, re-issue with `Type = unix.RTM_DELETE` and write; clear `r.added`. Removes exactly what was added (§8.2 step 6).
- `RefreshLAN()` = **gateway-follow** (§6.2/§8.2 step 5): re-read `parseDefaultGateway`; if the gateway changed, rewrite the server host route to the new gateway (delete old host route, add new). This is the macOS analogue of the Linux LAN snapshot.
- `newRouter(onLog)` returns `&darwinRouter{onLog: onLog}`.

**Steps:**
- [ ] **Step 1:** Implement per the shape; document each flag choice referencing §8.2.
- [ ] **Step 2 (build/vet/lint gates — MUST pass):** darwin + linux `go build`/`go vet`; `gofmt -l`; `golangci-lint run`; dev-host `go test ./internal/vpn/` (Phase-A route-builder tests still pass).
- [ ] **Step 3 (manual verification — G2, Patrick, as root):**
  1. `pvpnctl connect --mode tunnel`; `netstat -rn -f inet` shows `0/1` and `128.0/1` via the utun and a host route to the server IP via the physical gateway.
  2. `netstat -rn -f inet6` shows `::/1` and `8000::/1` as reject routes; an IPv6 `curl -6 https://example.com` fails (no v6 leak).
  3. Switch Wi-Fi networks; confirm the server host route follows the new gateway (`RefreshLAN`) and the tunnel survives.
  4. `pvpnctl disconnect`; `netstat -rn` shows every pvpn route gone (no leftovers).
  - **Gate G2**: reachability of `10.2.0.1`/LAN from the root daemon with no Local Network prompt.
- [ ] **Step 4 (commit):** `feat(m2): macOS router via PF_ROUTE (split-default + v6 reject + gateway-follow) (G2)`.

---

## Task 10: darwin utun tunnel

**Spec:** §8.1, §13 **G2**. Depends on Task 5 (conflict guard). Reuses `buildNetstackIpc`/`b64ToHex` from `netstacktunnel.go` (no build tag) and `stealth.NewTLSBind`.

**Files:**
- Modify: `internal/vpn/tunnel_darwin.go` (replace the stub)
- Modify: `internal/vpn/tunnel_darwin_test.go` (ensure the obsolete `TestDarwinStubsUnsupported` is gone — removed in Task 7; if not yet, remove it here)

**Context:** `connection.go` tunnel-mode (`doConnect`) calls `newTunnel("wireguard"|"stealth", onLog)` then `tun.Up(cfg)` with `cfg.Address = DefaultVPNAddress` (`10.2.0.2/32`) and, for WireGuard, `cfg.Endpoint = "<serverIP>:51820"`. `tun.CreateTUN("utun", mtu)` auto-assigns a `utunN` and `NativeTun.Name()` returns it (verified). wireguard-go's darwin TUN does **not** assign the interface address — M2 assigns `10.2.0.2` peer `10.2.0.1` and MTU with `ifconfig`. No fwmark on macOS (spec §6.2: `SetMark` is a no-op, the host route to the server prevents loops). MTU: 1420 WireGuard, `stealth.DefaultMTU` (1320) Stealth.

**Implementation shape (device-gated):**
- `type darwinUtunTunnel struct { tunDev tun.Device; wgDev *device.Device; bind conn.Bind; ifName string; ifIndex int; onLog func(string) }` satisfying `Tunnel` (`Up`/`Down`/`Close`/`Stats`/`InterfaceName`/`IfIndex`), modelled on `netstackTunnel`/`StealthManager`.
- `Up(cfg *TunnelConfig)`:
  1. **Conflict guard (§8.6):** `if other := conflictingUtun(""); other != "" { return fmt.Errorf("Another VPN is active on %s. Disconnect it, or use proxy mode.", other) }`.
  2. `mtu := cfg.MTU; if mtu == 0 { mtu = 1420; if cfg.Protocol == "stealth" { mtu = stealth.DefaultMTU } }`.
  3. `tunDev, err := tun.CreateTUN("utun", mtu)`; `name, _ := tunDev.Name()`; store `ifName`; `iface, _ := net.InterfaceByName(name)`; store `ifIndex`.
  4. Assign address: `exec.Command("ifconfig", name, "inet", "10.2.0.2", "10.2.0.1", "up").Run()` (and set MTU if `ifconfig` did not). Derive `10.2.0.2` from `cfg.Address` (strip `/32`).
  5. Bind: `stealth` → `stealth.NewTLSBind(cfg.ServerIP, port, sni)`; else `conn.NewDefaultBind()`.
  6. `wgDev := device.NewDevice(tunDev, bind, device.NewLogger(device.LogLevelError, "wg-utun: "))`; `uapi, _ := buildNetstackIpc(cfg)` (already omits fwmark, sets `allowed_ip=0.0.0.0/0`, keepalive, and picks the stealth endpoint); `wgDev.IpcSet(uapi)`; `wgDev.Up()`.
- `Down()`/`Close()`: close bind, close device (goroutine + 5s timeout like `netstackTunnel.cleanup`), close tunDev; `ifconfig <name> destroy` best-effort so the interface does not linger.
- `Stats()`: parse `wgDev.IpcGetOperation` (identical to `netstackTunnel.Stats`; factor a shared `parseWGStats(string) *PeerStats` if clean, else duplicate the small loop).
- `InterfaceName() string { return t.ifName }`; `IfIndex() int { return t.ifIndex }`.
- `newTunnel(protocol string, onLog func(string)) (Tunnel, error)` returns `&darwinUtunTunnel{onLog: onLog}` (protocol taken from `TunnelConfig` at `Up`, like netstack).

**Steps:**
- [ ] **Step 1:** Implement `darwinUtunTunnel` + `newTunnel`; ensure `TestDarwinStubsUnsupported` no longer exists (Task 7 deleted it); if `tunnel_darwin_test.go` is now empty, delete the file.
- [ ] **Step 2 (build/vet/lint gates — MUST pass):** darwin arm64 + amd64 + linux `go build`/`go vet`; `gofmt -l`; `golangci-lint run`; dev-host `go test ./internal/vpn/` (Phase-A tests pass; no device test added — a utun needs root).
- [ ] **Step 3 (manual verification — G2, Patrick, as root):**
  1. `pvpnctl connect --mode tunnel` (WireGuard) → `ifconfig` shows a `utunN` with `10.2.0.2 --> 10.2.0.1`; `pvpnctl status` shows connected; real traffic exits the Proton server (check exit IP).
  2. Force Stealth (`--protocol stealth`) and `smart` fallback; confirm both bring up the utun and pass traffic.
  3. With the Proton app (or another VPN) connected first, `pvpnctl connect --mode tunnel` refuses with the §8.6 message naming the foreign `utunN`.
  4. `pvpnctl disconnect` → the utun is destroyed (no leftover interface).
  - **Gate G2** (§13).
- [ ] **Step 4 (commit):** `feat(m2): macOS utun WireGuard/Stealth tunnel + conflict guard (G2)`.

---

## Task 11: darwin network-change + wake monitors

**Spec:** §8.5. Depends on Task 4 (pure predicate/dispatch/wake-gap).

**Files:**
- Modify: `internal/daemon/netevents_darwin.go` (replace the two `noopEvents{}` constructors with real monitors; keep the Task-4 pure helpers)
- Modify: `internal/daemon/netevents_darwin_test.go` (add a Start/Stop smoke test)

**Context:** The daemon wires `d.netMon = newNetworkMonitor(d.onNetworkChange)` and `d.sleepMon = newSleepMonitor(d.onSystemWake)` (`daemon.go:148,154`) and calls `.Stop()` on both. `netEvents` is just `interface{ Stop() }`. Mirror the Linux monitors' goroutine+stop-channel+debounce structure (`netmon.go`), but source events from a PF_ROUTE socket (network) and a 5s ticker (wake).

**Implementation shape (device-adjacent; the AF_ROUTE read is root-free but event delivery is not deterministic, so only Start/Stop is smoke-tested):**
- `newNetworkMonitor(onChange func()) netEvents`:
  - Open `fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)`; on error log + return `noopEvents{}` (mirrors Linux falling back to polling).
  - `ownPID := os.Getpid()`.
  - Reader goroutine: `buf := make([]byte, 2048)`; loop `n, _ := unix.Read(fd, buf)`; `dispatchRouteBuf(buf[:n], ownPID, kick)` (Task 4) where `kick` pushes into a debounce channel (reuse the 500ms debounce pattern from `netmon.go`); on stop, close `fd` to unblock `Read`.
  - Debounce goroutine → `onChange()`; return a `*darwinNetMon` whose `Stop()` closes the stop channel + the socket and waits.
- `newSleepMonitor(onWake func()) netEvents`:
  - Ticker goroutine every 5s; track `prevWall := time.Now()` and `prevMono := time.Now()` (Go's `time.Now()` carries a monotonic reading; compute `wallDelta` via `.Round(0)` stripped times and `monoDelta` via monotonic subtraction — or keep an explicit monotonic baseline with `time.Since`). On each tick, if `wakeGapExceeded(wallDelta, monoDelta, wakeThreshold)` call `onWake()`; reset baselines.
  - `Stop()` closes the stop channel.
- Both constructors must return non-nil (the `TestNewMonitorsNeverNil` invariant in `netevents_test.go` holds on all OSes).

**Steps:**
- [ ] **Step 1:** Implement both monitors; add a smoke test:
  ```go
  func TestDarwinMonitors_StartStop(t *testing.T) {
  	n := newNetworkMonitor(func() {})
  	s := newSleepMonitor(func() {})
  	n.Stop()
  	s.Stop()
  	n.Stop() // double-stop must not panic
  }
  ```
- [ ] **Step 2 (build/vet/lint/test gates — MUST pass):** darwin + linux `go build`/`go vet`; `go test ./internal/daemon/` on the dev host (Phase-A pure tests + the smoke test pass; `-race` clean); `gofmt -l`; `golangci-lint run`.
- [ ] **Step 3 (manual verification — Patrick, as root):**
  1. Connected in tunnel mode, switch Wi-Fi networks → the daemon log shows a network-change-triggered reconnect check within ~1s (no feedback loop from our own route edits).
  2. Sleep the Mac >1 min, wake → the log shows a wake-triggered reconnect check and the tunnel recovers.
  - (No dedicated gate; covered by the §14 manual checklist "sleep and wake / switching Wi-Fi networks".)
- [ ] **Step 4 (commit):** `feat(m2): macOS network-change (PF_ROUTE) + wake (clock-jump) monitors`.

---

## Task 12: darwin `ForceCleanup` / `CleanupIfNoTunnel`

**Spec:** §8.6, §12. Depends on Task 3 (route delete builders), Task 8 (`DetectBackend`→scutil RevertDNS), Task 6 (`killSwitchMarkerExists`).

**Files:**
- Modify: `internal/vpn/cleanup_darwin.go` (replace the no-op stubs)

**Context:** `daemon.go:145` calls `vpn.ForceCleanup()` at start and the Stop path calls it too; it must remove leftover pvpn routes and `scutil` keys, and flush the pf anchor **only** when `killswitch.state` is absent (fail closed — mirrors the Linux `prebootStateExists()` guard in `cleanup.go`). `CleanupIfNoTunnel` is used only by the standalone TUI, which is out of scope on macOS (§3), so it can be minimal.

**Implementation shape (device-gated; the marker-decision branch is the host-testable part, already covered via Task 6's `killSwitchMarkerExists`):**
- `ForceCleanup()`:
  1. Remove the pvpn routes: issue `RTM_DELETE` for the `0.0.0.0/1`, `128.0.0.0/1` (via any utun — best-effort; if the utun is gone the kernel already purged them), `::/1`, `8000::/1`, and any pvpn server host route. Simplest robust form: enumerate routes and delete our split-defaults + v6 rejects by destination/mask using the `routebuild_darwin.go` delete messages; swallow `ESRCH`.
  2. Remove `scutil` keys: `if b, err := network.DetectBackend(); err == nil { b.RevertDNS(0) }` (on darwin this is the scutil backend; `RevertDNS` just removes the keys, safe after a crash).
  3. `if !killSwitchMarkerExists() { pfctl -a com.apple/250.pvpn -F all }` — flush the anchor only when the marker is absent; with the marker present the rules stay up (fail closed, §8.4/§8.6).
- `CleanupIfNoTunnel()`: minimal — call `ForceCleanup()` (standalone TUI unsupported on macOS, so no "is the tunnel alive" check is needed).

**Steps:**
- [ ] **Step 1:** Implement; import `internal/network` (already a dependency of the vpn package? confirm — `connection.go` imports it, so the package already depends on it; adding to `cleanup_darwin.go` is fine and darwin-only).
- [ ] **Step 2 (build/vet/lint gates — MUST pass):** darwin + linux `go build`/`go vet`; `gofmt -l`; `golangci-lint run`; dev-host `go test ./internal/vpn/`.
- [ ] **Step 3 (manual verification — Patrick, as root):**
  1. Connect tunnel mode with kill switch OFF; hard-kill `pvpnd`; restart → `netstat -rn` has no pvpn routes, `scutil` has no pvpn keys, the pf anchor is empty.
  2. Connect with kill switch ON; hard-kill `pvpnd`; restart → the pf anchor rules are STILL present (marker present, fail closed) and Task 13 re-applies/maintains them; routes/scutil keys from the dead session are cleaned.
- [ ] **Step 4 (commit):** `feat(m2): macOS ForceCleanup (routes + scutil keys + marker-gated pf flush)`.

---

## Task 13: daemon-start kill-switch re-apply (macOS boot marker)

**Spec:** §8.4 ("When pvpnd starts, if the marker exists, it re-applies the pf rules using the pinned API IPs"). On Linux this is the systemd preboot unit, so the darwin function does the work and the Linux function is a no-op. Depends on Task 7 (kill switch) + Task 6 (marker/api-ips).

**Files:**
- Create: `internal/vpn/reapplyks_darwin.go`
- Create: `internal/vpn/reapplyks_linux.go`
- Modify: `internal/daemon/daemon.go` (one additive call in `Run`)

**Context:** This is the **only** shared-file edit in M2. The added call is a compiled no-op on Linux, so Linux behaviour is unchanged (the existing preboot systemd unit continues to own boot-time re-apply there).

**Implementation shape:**
- `reapplyks_linux.go` (`//go:build linux`):
  ```go
  //go:build linux

  package vpn

  // ReapplyKillSwitchIfPersisted is a no-op on Linux: the systemd preboot
  // unit (pvpn-preboot-killswitch.service) re-applies the kill switch at
  // boot before any interface comes up. See preboot.go.
  func ReapplyKillSwitchIfPersisted() {}
  ```
- `reapplyks_darwin.go` (`//go:build darwin`) — device-gated body; decision branch (marker absent → return) is the host-testable part:
  ```go
  //go:build darwin

  package vpn

  import (
  	"log"
  	"net"
  )

  // ReapplyKillSwitchIfPersisted re-applies the pf kill switch at daemon
  // start if the macOS marker is present (spec §8.4, D11). macOS has no
  // early-boot unit, so pvpnd itself restores the fail-closed policy using
  // the pinned API IPs. The tunnel interface is not up yet, so rules render
  // with tunnelIf = "" (KillSwitch.Enable re-renders once connected).
  func ReapplyKillSwitchIfPersisted() {
  	if !killSwitchMarkerExists() {
  		return
  	}
  	var apiIPs []net.IP
  	for _, s := range LoadPinnedAPIIPs() {
  		if ip := net.ParseIP(s); ip != nil {
  			apiIPs = append(apiIPs, ip)
  		}
  	}
  	ks, err := newKillSwitch()
  	if err != nil {
  		log.Printf("kill switch: re-apply at start failed to construct: %v", err)
  		return
  	}
  	// serverIP is unknown until the next connect; pass nil (the server pass
  	// line is simply omitted — reconnect's step-0 Enable adds the real one).
  	if err := ks.Enable(nil, apiIPs); err != nil {
  		log.Printf("kill switch: re-apply at start failed: %v", err)
  	}
  }
  ```
  (Confirm `buildPFRules` tolerates a nil `serverIP` — `serverIP.To4()` on a nil `net.IP` returns nil, so the server pass line is skipped; add a Phase-A assertion `TestBuildPFRules_NilServerIP` in Task 1's file if not already covered.)
- `daemon.go` `Run`: add immediately after the `LoadPinnedAPIIPs`/`ForceCleanup` block (around line 145):
  ```go
  // Re-apply a persisted kill switch (macOS boot marker). No-op on Linux,
  // where the systemd preboot unit owns boot-time re-apply.
  vpn.ReapplyKillSwitchIfPersisted()
  ```
  Order it **after** `vpn.ForceCleanup()` (so cleanup's marker-gated logic runs first) — note `ForceCleanup` already leaves the anchor intact when the marker is present, and this call then (re)asserts the exact ruleset.

**Steps:**
- [ ] **Step 1 (test the no-op + decision):** Add a Linux test asserting `ReapplyKillSwitchIfPersisted()` does not panic, and (darwin) that with no marker it is a no-op (reuse `redirectKSPaths` from Task 6): `go test ./internal/vpn/`.
- [ ] **Step 2:** Implement both files; add the `daemon.go` call.
- [ ] **Step 3 (build/vet/lint/test gates — MUST pass):** darwin + linux `go build`/`go vet`/`go test ./...`/`-race`; `gofmt -l`; `golangci-lint run`; `go mod tidy` leaves go.mod/go.sum unchanged.
- [ ] **Step 4 (manual verification — G3, Patrick, as root):** connect tunnel mode with kill switch ON; `sudo launchctl kickstart -k system/com.github.yourdoritos.pvpnd` (or kill + relaunch); confirm the pf anchor rules are present again after restart (marker-driven), before any connect. Reboot: confirm the documented gap (no protection between boot and `pvpnd` starting under launchd) and that once `pvpnd` starts the rules are restored.
- [ ] **Step 5 (commit):** `feat(m2): re-apply persisted kill switch at daemon start on macOS (no-op on Linux)`.

---

## Task 14 (flagged / optional): make `tunnel` the default connection mode on macOS

**Spec:** §6.3 ("tunnel (the default)"). This flips the macOS fresh-config default now that tunnel mode works. **Open decision for Patrick** (see report) — gate it behind G2+G3 passing. If Patrick prefers to keep proxy as the macOS default until the full tunnel is field-tested, **skip this task**; it is self-contained and reversible.

**Files:**
- Modify: `internal/config/paths_darwin.go` (`osDefaultConnectionMode`)
- Modify: any `paths_darwin` test asserting the default (grep first)

**Steps:**
- [ ] **Step 1:** Change `osDefaultConnectionMode = "proxy"` → `"tunnel"` and update the comment (remove "host tunnel is not implemented on macOS yet"). This only affects *new* configs; existing configs keep their stored value.
- [ ] **Step 2 (gates):** darwin + linux `go build`/`go vet`/`go test ./internal/config/`; `gofmt -l`; `golangci-lint run`.
- [ ] **Step 3 (manual verification):** fresh install (no `config.toml`) on a Mac → `pvpnctl connect` (no `--mode`) brings up the full tunnel.
- [ ] **Step 4 (commit):** `feat(m2): default macOS connection mode to tunnel`.

---

## Task 15: final integration verification + docs

**Spec:** §8 (whole), §14 (testing/CI), §8.4 (document the boot-window gap in the README).

**Files:**
- Modify: `todo.md` (mark M2 tasks complete)
- Modify: `README.md` (macOS full-tunnel usage; the documented boot-time kill-switch gap under launchd)

**Steps:**
- [ ] **Step 1 (dual-OS green — MUST pass, record output in the PR):**
  - `GOOS=darwin GOARCH=arm64 go build ./... && GOOS=darwin GOARCH=arm64 go vet ./...`
  - `GOOS=darwin GOARCH=amd64 go build ./...`
  - Dev host (darwin): `go test ./... && go test -race ./...`
  - Linux container: `go build ./... && go vet ./... && go test ./... && go test -race ./...`
  - `gofmt -l .` (no output); `golangci-lint run` (v2.12.2) clean; `go mod tidy` leaves go.mod/go.sum unchanged.
- [ ] **Step 2 (docs):** README — add a "macOS full tunnel" section (`pvpnctl connect --mode tunnel`, kill switch, IPv6 blocking) and a note that between boot and `pvpnd` starting under launchd there is **no** kill-switch protection (unlike Linux's preboot unit), per §8.4. `todo.md` — tick the M2 items.
- [ ] **Step 3 (commit):** `docs(m2): macOS full-tunnel usage + boot-window kill-switch gap; todo upkeep`.
- [ ] **Step 4:** Confirm the consolidated real-device checklist below is complete and hand it to Patrick.

---

## Real-device verification (for Patrick)

M2's device-touching code cannot be exercised in CI or on the dev host without **root + a real Proton account**. Run this on a Mac (both Apple Silicon and, if available, Intel) once the branch builds green. It consolidates the §13 gates and the §14 macOS manual checklist. Record pass/fail per item in the PR.

**Gate G2 — routing, DNS, Local Network (Tasks 8, 9, 10):**
- [ ] A root launchd `pvpnd` reaches `10.2.0.1` and LAN addresses with **no** macOS Local Network prompt (if a prompt appears, document the one-time approval).
- [ ] `pvpnctl connect --mode tunnel` (WireGuard): `ifconfig` shows `utunN` = `10.2.0.2 --> 10.2.0.1`; traffic exits via the Proton server (verify exit IP).
- [ ] `netstat -rn -f inet` shows `0/1` + `128/1` via the utun and a host route to the server via the physical gateway; `netstat -rn -f inet6` shows `::/1` + `8000::/1` reject; `curl -6` fails (no v6 leak).
- [ ] `scutil --dns` lists `10.2.0.1` **first** (default resolver, not scoped); `dig example.com` (no `@`) uses it; a NetShield-blocked domain resolves to `0.0.0.0`.
- [ ] Stealth (`--protocol stealth`) and `smart` fallback both bring up the utun and pass traffic.
- [ ] Switch Wi-Fi networks → the server host route follows the new gateway; the tunnel survives.
- [ ] `pvpnctl disconnect` → utun destroyed; all pvpn routes gone; `scutil` pvpn keys removed; resolver restored.

**Gate G3 — pf kill switch (Tasks 7, 13):**
- [ ] `sudo pfctl -a com.apple/250.pvpn -sr` shows the allow-list + `block drop out quick all`; `pfctl -E`/`-X` token behaves (pf not disabled for other users on `Disable`).
- [ ] Killing non-tunnel pf states stops a pre-existing TCP connection when the tunnel drops (F-2 parity). If the anchor/token/state-kill misbehave on the current macOS, fall back to a dedicated `/etc/pf.conf` anchor added by the installer (back up the original).
- [ ] Kill switch with Wi-Fi off and with `pvpnd` killed: no leak.
- [ ] Reconnect + cert refresh work while blocked (pinned API IPs pass).
- [ ] Restart `pvpnd` with the marker present → anchor rules restored before any connect. Reboot: confirm the documented boot-window gap, then restoration once `pvpnd` starts.

**§14 general macOS checklist:**
- [ ] Connect/disconnect in tunnel mode and proxy mode (proxy mode unchanged by M2 — regression check).
- [ ] Sleep and wake → wake monitor triggers a reconnect check; tunnel recovers.
- [ ] Switching Wi-Fi networks → network-change monitor triggers within ~1s (no feedback loop from our own route edits).
- [ ] Another VPN active (Proton app / Tailscale exit) → `--mode tunnel` refuses with the §8.6 message.
- [ ] Hard-kill `pvpnd` → `ForceCleanup` at next start removes routes + scutil keys (and keeps the anchor when the marker is present).
- [ ] Port forwarding with a torrent client (existing NAT-PMP code, unchanged — smoke test only).
- [ ] (If Task 14 applied) fresh install defaults to tunnel mode.
- [ ] Free-account check (optional; needs a separate free login).
