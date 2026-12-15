# M4 — Port Forwarding in Proxy Mode: Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers-extended-cc:subagent-driven-development (if subagents available) or superpowers-extended-cc:executing-plans to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make port forwarding work end-to-end in **proxy** mode: drive NAT-PMP through the in-process netstack to obtain the forwarded port, then relay inbound TCP+UDP for that port from the netstack to the user's local app on `127.0.0.1:P`.

**Architecture — corrected after plan review (this is the crux):** Port forwarding has **two** halves, and proxy mode is missing **both** today:
1. **Getting the port (NAT-PMP).** `PortForwarder` (`internal/vpn/portforward.go`) is created only at `connection.go:608`, inside `doConnect`'s `if certFeatures.PortForwarding` block. But `doConnect` returns early for proxy mode at `connection.go:350` (`if mode=="proxy" { return c.doConnectProxy(...) }`), and `doConnectProxy` (connection.go:649–793) creates **no** forwarder. Worse, `PortForwarder` talks to the gateway via `natpmp.NewClientWithTimeout(net.ParseIP("10.2.0.1"), …)` — a UDP socket on the **host** network (portforward.go:102). In proxy mode `10.2.0.1` lives inside the netstack with no host route, so even if started it could not reach the gateway. `go-nat-pmp` v1.0.2 offers **no** public transport injection (its `caller` is unexported; constructors hardcode `net.DialUDP`). So proxy mode needs NAT-PMP **driven through the netstack** — spec §11 bullet 1: "a NAT-PMP client … with an injectable UDP dialer … transport behind an interface. Tunnel mode keeps using the host network."
2. **Delivering the traffic (relay).** In tunnel mode, Proton forwards inbound to port E on the utun → the host app hears it directly (already works). In proxy mode the tunnel is the in-process gVisor netstack, so inbound to E lands in the netstack and dies. This milestone adds a **relay**: listen inside the netstack on TCP/UDP E and forward to `127.0.0.1:E`.

So M4 = (A) NAT-PMP over the netstack in proxy mode, started in `doConnectProxy`, and (B) the inbound relay — both wired in `doConnectProxy` only. The existing tunnel-mode forwarder path (`connection.go:588` block, host-network NAT-PMP) is left **byte-for-byte untouched**, which strengthens the zero-tunnel-change invariant.

**Design seams (mirror the existing proxy↔`nsDialer` decoupling):**
- `internal/vpn/portforward.go` grows a small **transport interface** so the UDP exchange is injectable; the default (tunnel) transport wraps today's `go-nat-pmp` host client (no behaviour change), and proxy mode injects a netstack transport.
- The relay lives in `internal/proxy` behind a `NetListener` seam (listen inside the tunnel) + a `HostDialer` seam (dial the loopback app); `internal/vpn` supplies the netstack-backed implementations, exactly like `nsDialer`.
- `PortForwarder` gains an `onPort` callback (fired from its single `setPort` mutation point); in proxy mode the `Connection` wires it to `relay.Retarget(E)`.

**Tech Stack:** Go; NAT-PMP RFC 6886 (12-byte request / 16-byte response to UDP `:5351`); `golang.zx2c4.com/wireguard/tun/netstack` (`*netstack.Net`: `DialUDPAddrPort`, `ListenTCPAddrPort`, `ListenUDPAddrPort` — these take `netip.AddrPort`/`*net.UDPAddr`, **not** a bare port, and return `*gonet.TCPListener`/`*gonet.UDPConn` satisfying `net.Listener`/`net.PacketConn`); existing `go-nat-pmp` (kept for tunnel); the `internal/vpn/proxy_e2e_test.go` bindtest harness.

**Scope decisions (confirmed with the user):** full **TCP + UDP** relay (incl. UDP NAT table, 60s idle); **hermetic-test-first** — the user is unsure of live P2P testing, so every behaviour (incl. NAT-PMP over the netstack via a fake responder) is proven in-process; live verification is an optional later step, not a gate.

**Out of scope:** tunnel-mode PF (already works, untouched); IPv6 inbound (mirror the IPv4-only proxy path); replacing `go-nat-pmp` for tunnel mode.

**Invariants every task must preserve:**
- **Zero change to tunnel mode and Linux tunnel behaviour.** All new runtime wiring is inside `doConnectProxy` / proxy-guarded. The transport refactor in `portforward.go` must keep the tunnel path calling the same `go-nat-pmp` client (prove it with the existing `pf_timing_test.go` staying green).
- Relay dials the **host** loopback with the stdlib (real OS network) — correct in proxy mode, where `doConnectProxy` installs no routes/kill switch. Dial target is injectable for tests.
- Additive IPC only (`omitempty`).

**Verification gate (run at the end of every task before committing):**
```
gofmt -l <changed .go files>                       # must print nothing
GOOS=darwin go build ./... && GOOS=darwin go vet ./...
GOOS=linux  go build ./... && GOOS=linux  go vet ./...
go test ./...                                       # darwin host; add -race on the vpn pkg
GOOS=darwin ~/go/bin/golangci-lint run ./<changed pkgs>...
GOOS=linux  ~/go/bin/golangci-lint run ./<changed pkgs>...
```

---

## File Structure

- **Modify** `internal/vpn/portforward.go` — (a) abstract the NAT-PMP transport behind an interface (`natPMPTransport`), default = a thin wrapper over today's `go-nat-pmp` host client; (b) add `onPort` callback fired from `setPort`. No tunnel behaviour change.
- **Create** `internal/vpn/natpmp_netstack.go` — a minimal RFC-6886 client over an injectable `net.PacketConn` (used for proxy mode); it defines the `natPMPDialer` seam, whose netstack implementation lives in `nslistener.go`.
- **Create** `internal/proxy/relay.go` — `NetListener`/`HostDialer` seams, `Relay` (`New`, `Retarget`, `Stop`, `LocalStatus`), TCP accept→dial→copy, UDP per-peer NAT table (60s idle). **Per-generation** WaitGroup.
- **Create** `internal/proxy/relay_test.go` — hermetic unit tests.
- **Create** `internal/vpn/nslistener.go` — `nsListener` (adapts `*netstack.Net` to `proxy.NetListener`, binds `localV4:E`) + `nsNATPMPDialer` (the netstack `natPMPDialer` to `10.2.0.1:5351`), both mirroring `nsDialer`.
- **Create** `internal/vpn/pfrelay_e2e_test.go` — bindtest E2E: a fake NAT-PMP responder on the server netstack (`10.2.0.1:5351`) proving the map traverses the tunnel, plus external-peer→relay→loopback for TCP and UDP.
- **Modify** `internal/vpn/connection.go` — in `doConnectProxy`: start the proxy forwarder (netstack transport) + relay; wire `onPort→Retarget`; stop both in `teardown()`; add `PortForwardLocalStatus()`.
- **Modify** `internal/ipc/protocol.go` — add `StatusData.PortForwardLocal string json:"port_forward_local,omitempty"`.
- **Modify** `internal/daemon/daemon.go` — set `data.PortForwardLocal` from the connection (daemon.go:577 block).
- **Modify** `cmd/pvpnctl/main.go` — **add** a base `Port forward:` status line (none exists today — `cmdStatus` only shows it in `--json`) + the relay hint.
- **Modify** `internal/tui/status.go` — carry + render the relay status; update **all** forwarded-port spots (lines ~64, 74, 115, 227, 287).
- **Modify** `internal/i18n/locales/en.toml` + `de.toml` (hard requirement: `TestGermanComplete` demands de parity) — new `status.*` keys; fr/others optional.
- **Modify** `README.md`, `docs/usage.md`, `docs/architecture.md`, `todo.md`.

---

## Task 1: `portforward.go` — transport seam + `onPort` callback (zero tunnel change)

**Files:** Modify `internal/vpn/portforward.go`; test in `internal/vpn/portforward_seam_test.go` (new) and existing `pf_timing_test.go` stays green.

Abstract the NAT-PMP exchange so proxy mode can inject a netstack transport, without changing what tunnel mode does. Add the port-change callback the relay needs.

- [ ] **Step 1: Write failing tests** (`portforward_seam_test.go`):
  - `TestPortForwarder_UsesInjectedTransport`: construct a `PortForwarder` with a fake transport that returns a fixed external port for udp and tcp; drive one `mapBoth()` (or the exported seam) and assert it reports that port + `TCP+UDP`. Proves the forwarder calls the interface, not a hardcoded client.
  - `TestPortForwarder_OnPortFiresOnChangeOnly` (from the old plan): zero-value handle, `SetOnPort`, call `setPort(40000,true)/setPort(40000,true)/setPort(40001,true)/setPort(0,false)` → callback fires `[40000, 40001, 0]`.
- [ ] **Step 2: Run, verify fail.**
- [ ] **Step 3: Implement:**
  - Define `type natPMPTransport interface { addPortMapping(proto string, internalPort, externalPort, lifetime int) (mappedExternal uint16, err error) }`.
  - Default host transport: `type hostNATPMP struct{ c *natpmp.Client }`; `addPortMapping` calls `c.AddPortMapping(...)` and returns `res.MappedExternalPort` — **check `err` first** (`go-nat-pmp` returns `(nil, err)` on a gateway error; never deref `res` on error). `NewPortForwarder(onLog)` builds `hostNATPMP{natpmp.NewClientWithTimeout(net.ParseIP(natPMPGateway), natPMPTimeout)}` — **tunnel path unchanged**.
  - Add `NewPortForwarderWithTransport(onLog func(string), t natPMPTransport) *PortForwarder` for proxy mode.
  - Replace the two `pf.client.AddPortMapping(...)` calls in `mapBoth` with `pf.transport.addPortMapping(...)`; keep the UDP-authoritative / TCP-same-port logic and the `internal=0` invariant (see the `natPMPInternalPort` comment — do not change it). The `Stop()` unmap (`AddPortMapping("udp",0,0,0)`/tcp) also goes through the transport.
  - Add `onPort func(uint16, string)` + `SetOnPort`; in `setPort`, when the port changes (incl →0) and not stopped, capture `onPort`+new port+protocols and invoke **after unlocking** `pf.mu` (never hold the lock across the callback — it calls into the relay).
- [ ] **Step 4: Green** — new tests + **existing `pf_timing_test.go` still pass unchanged** (tunnel-behaviour proof).
- [ ] **Step 5: Verification gate** on `./internal/vpn/`.
- [ ] **Step 6: Commit** — `refactor(vpn): injectable NAT-PMP transport + onPort callback (no tunnel change)`.

---

## Task 2: Minimal RFC-6886 NAT-PMP client over an injectable PacketConn

**Files:** Create `internal/vpn/natpmp_netstack.go` (the client half); test `internal/vpn/natpmp_netstack_test.go`.

A ~80-line NAT-PMP client that performs one `AddPortMapping` exchange over a supplied `net.PacketConn` to `10.2.0.1:5351`, implementing `natPMPTransport`. This is what proxy mode injects; the PacketConn comes from the netstack (Task 5).

- [ ] **Step 1: Write failing test** against a **fake responder** on an in-memory UDP pair (two `net.ListenPacket("udp","127.0.0.1:0")` sockets): the test responder reads the 12-byte request (version 0, op 1=UDP/2=TCP, reserved, internal port, suggested external, lifetime), replies with a valid 16-byte response (op|0x80, result=0, epoch, internal, external=12345, lifetime). Assert `addPortMapping("udp",0,0,60)` returns `12345`. Add a result!=0 (error) case and a short-timeout case.
- [ ] **Step 2: Run, verify fail.**
- [ ] **Step 3: Implement** `netstackNATPMP`:
  - `type natPMPDialer interface { DialNATPMP() (net.PacketConn, net.Addr, error) }` — returns a PacketConn bound tunnel-side and the gateway addr (`10.2.0.1:5351`). (Task 5 provides the netstack impl.)
  - `netstackNATPMP{dial natPMPDialer; timeout time.Duration}` implements `natPMPTransport.addPortMapping`: open the PacketConn, build the 12-byte request (RFC 6886 §3.3: `[0, op, 0,0, internal(2 BE), suggestedExternal(2 BE), lifetime(4 BE)]` where op=1 udp / 2 tcp), `WriteTo` to the gateway, `ReadFrom` with a deadline, validate (len≥16, response op == request op|0x80, result code 0), return the external port (bytes 10–11 BE). Map a non-zero result code / timeout to a descriptive error. Close the PacketConn.
  - Keep retry semantics out of here — `PortForwarder.run` already owns renewal/backoff.
- [ ] **Step 4: Green.** `go test ./internal/vpn/ -run NATPMP -v`.
- [ ] **Step 5: Verification gate** on `./internal/vpn/`.
- [ ] **Step 6: Commit** — `feat(vpn): minimal RFC-6886 NAT-PMP client over an injectable transport`.

---

## Task 3: Relay core + TCP + lifecycle

**Files:** Create `internal/proxy/relay.go` + `internal/proxy/relay_test.go`.

The relay with correct lifecycle. **Per-generation WaitGroup** (fix from review #4): each `Retarget` generation owns its own `sync.WaitGroup` captured locally before any unlock, so a concurrent `Retarget`/`Stop` can never `Add` onto a WaitGroup another transition is `Wait`ing on. Serialize all transitions under a dedicated lifecycle mutex; never hold it across `wg.Wait()` or I/O.

- [ ] **Step 1: Write failing tests** (`relay_test.go`): use a `fakeNetListener` backed by real `127.0.0.1:0` listeners (records the chosen addr) and an injectable `HostDialerFunc`.
  - `TestRelay_TCP_RelaysToLoopback`: real loopback "app" echoes `ack:<data>`; `Retarget(E)`; dial the relay's tunnel-side TCP addr; assert `ack:hello` round-trips.
  - `TestRelay_TCP_NoLocalListener_SetsStatus`: host dialer always refuses; after an inbound dial, `LocalStatus()==StatusNoLocalListener` and inbound is closed.
  - `TestRelay_Retarget_MovesListeners`: `Retarget(P1)`; then `Retarget(P2)`; old tunnel-side addr no longer accepts, new one serves.
  - `TestRelay_Retarget_Zero_Stops` / `TestRelay_Stop_Idempotent` / `TestRelay_Retarget_Same_IsNoop`.
  - `TestRelay_ConcurrentRetargetStop_NoHang`: fire several `Retarget`/`Stop` from goroutines with `-race`; must terminate (guards the per-generation WaitGroup fix). Wrap in a `deadline`/`t.Deadline` or a timeout channel so a regression hangs the test instead of the suite. When `Stop` wins the race, also assert final-state consistency: `LocalStatus()==StatusIdle` and no listener left bound.
- [ ] **Step 2: Run, verify fail** (undefined symbols).
- [ ] **Step 3: Implement** `relay.go`: `NetListener`, `HostDialer`/`HostDialerFunc`, status consts (`StatusIdle=""`, `StatusRelaying="relaying"`, `StatusNoLocalListener="no-local-listener"`), `Relay`, `NewRelay` (NOT `New` — `proxy.New` is already the Server constructor), `Retarget` (bind TCP+UDP via `NetListener`; on same port no-op; on 0 stop; **capture a fresh `*sync.WaitGroup` + `done` channel per generation**, store `cancel`), `Stop` (idempotent), `serveTCP` accept-loop + `handleTCP` (dial host via `HostDialer`, refused→`setNoLocal(true)`+close; else bidirectional `io.Copy`), `LocalStatus`. `serveUDP` is a `// TODO(Task 4)` stub so the package builds. Document that per-connection `handleTCP` goroutines are intentionally **not** tracked by the generation WaitGroup (bounded; drained by their own conn close), with a comment.
- [ ] **Step 4: Green** incl. `-race` on the concurrency test.
- [ ] **Step 5: Verification gate** on `./internal/proxy/` (with `-race`).
- [ ] **Step 6: Commit** — `feat(proxy): inbound port-forward relay core + TCP path (per-generation lifecycle)`.

---

## Task 4: Relay UDP + per-peer NAT table

**Files:** Modify `internal/proxy/relay.go`; test `internal/proxy/relay_test.go`.

Each remote peer gets its own host-side UDP socket to `127.0.0.1:E`; replies route back to that peer; entries expire after `r.udpIdle` (60s default, injectable).

- [ ] **Step 1: Write failing tests:** `TestRelay_UDP_PerPeerNATAndReplies` (two peers, isolated replies, via a real loopback UDP echo; `r.udpIdle=200ms`; after idle `r.natSize()==0`). Add `natSize()` test-only accessor under the UDP mutex.
- [ ] **Step 2: Run, verify fail** (stub returns nothing).
- [ ] **Step 3: Implement** `serveUDP` + NAT table: `map[string]*udpFlow{host net.Conn; last time}`, its own `sync.Mutex` (never held across I/O); per-peer lazy `host.Dial("udp", loopback(E))` + a reader goroutine copying host→peer via `udpConn.WriteTo(payload, peerAddr)`; an idle sweeper (tied to the generation `done`, counted in the generation WaitGroup) closing+removing flows idle beyond `r.udpIdle`.
- [ ] **Step 4: Green** (TCP + UDP + eviction), `-race`.
- [ ] **Step 5: Verification gate** on `./internal/proxy/` (with `-race`).
- [ ] **Step 6: Commit** — `feat(proxy): UDP relay with per-peer NAT table + idle eviction`.

---

## Task 5: Netstack adapters (`nsListener` + NAT-PMP dialer)

**Files:** Create `internal/vpn/nslistener.go`; test `internal/vpn/nslistener_test.go`. Ordered here because it depends on `proxy.NetListener` (Task 3) and `natPMPDialer` (Task 2).

Two small netstack adapters, both mirroring `nsDialer` (bind the tunnel's own IPv4 so gVisor has a routable source — see the `nsDialer.DialUDP` comment at netstackdialer.go:36–42):
- `nsListener{n *netstack.Net; localV4 netip.Addr}` → `proxy.NetListener`: `ListenTCP(port)`/`ListenUDP(port)` via `n.ListenTCPAddrPort(netip.AddrPortFrom(localV4, port))` / `n.ListenUDPAddrPort(netip.AddrPortFrom(localV4, port))`.
- `nsNATPMPDialer{n *netstack.Net; localV4 netip.Addr}` → `natPMPDialer`: `DialNATPMP()` returns `n.ListenUDPAddrPort(netip.AddrPortFrom(localV4, 0))` as the PacketConn and `&net.UDPAddr{IP: net.ParseIP(natPMPGateway), Port: 5351}` as the gateway addr; the minimal client (Task 2) uses `WriteTo`/`ReadFrom`.

- [ ] **Step 1: Write failing test:** create one netstack via `netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("10.2.0.2")}, nil, 1420)`; assert `nsListener{n, 10.2.0.2}.ListenTCP(12345)` and `.ListenUDP(12345)` succeed and bind port 12345; assert `nsNATPMPDialer{n,10.2.0.2}.DialNATPMP()` returns a non-nil PacketConn + a gateway addr of `10.2.0.1:5351`. Close everything.
- [ ] **Step 2: Run, verify fail.**
- [ ] **Step 3: Implement** both adapters in `nslistener.go`; add `var _ proxy.NetListener = nsListener{}` and `var _ natPMPDialer = nsNATPMPDialer{}` assertions.
- [ ] **Step 4: Green.**
- [ ] **Step 5: Verification gate** on `./internal/vpn/`.
- [ ] **Step 6: Commit** — `feat(vpn): netstack adapters for inbound relay + NAT-PMP transport`.

---

## Task 6: Wire NAT-PMP + relay into `doConnectProxy`

**Files:** Modify `internal/vpn/connection.go`. (End-to-end proof is Task 7.)

Start the proxy-mode forwarder (netstack transport) and the relay **inside `doConnectProxy`** — the reachable proxy path. The tunnel-mode block at `connection.go:588` is **not touched**.

- [ ] **Step 1:** Add fields to `Connection`: `portRelay *proxy.Relay` (and reuse `portFwd *PortForwarder`).
- [ ] **Step 2:** In `doConnectProxy`, after the tunnel/LocalAgent are up and port forwarding is enabled — read `c.lastCertFeats.PortForwarding` (the `Connection` field set in `Connect` at connection.go:270, before `doConnectProxy` runs; `doConnectProxy`'s signature does not take `certFeatures`, so use the field, don't thread a new param):
  - `nl := nsListener{n: c.currentNet(), localV4: c.proxyTun.LocalV4()}` (proxyTun is set at connection.go:732/753, before this wiring point; same local v4 `nsDialer` uses).
  - `rel := proxy.NewRelay(nl, proxy.HostDialerFunc(net.Dial), onLog)`; store `c.portRelay = rel` under lock.
  - `tr := netstackNATPMP{dial: nsNATPMPDialer{n: c.currentNet(), localV4: c.proxyTun.LocalV4()}, timeout: natPMPTimeout}`.
  - `pf := NewPortForwarderWithTransport(onLog, tr)`; `pf.SetOnPort(func(p uint16, _ string){ if err := rel.Retarget(p); err != nil { onLog(fmt.Sprintf("port-forward relay retarget %d: %v", p, err)) } })`; **then** prime once: `rel.Retarget(pf.Port())` (covers a grant that raced `SetOnPort`). Store `c.portFwd = pf` under lock.
- [ ] **Step 3:** In `teardown()` (connection.go:1412 area), snapshot `c.portRelay` and after `pf.Stop()` call `rel.Stop()` (forwarder first so no new port is reported mid-teardown; then relay).
- [ ] **Step 4:** Add `PortForwardLocalStatus() string` getter (returns `""` when `c.portRelay==nil`, else `rel.LocalStatus()`).
- [ ] **Step 5:** Build+vet both GOOS; `go test ./internal/vpn/` (existing tunnel tests green = tunnel path unchanged).
- [ ] **Step 6: Verification gate** on `./internal/vpn/`.
- [ ] **Step 7: Commit** — `feat(vpn): start NAT-PMP (netstack) + inbound relay in proxy mode`.

---

## Task 7: Hermetic end-to-end (NAT-PMP over netstack + relay inbound)

**Files:** Create `internal/vpn/pfrelay_e2e_test.go`.

Prove both halves over the **real** wireguard tunnel with no live Proton, using the two-device bindtest harness pattern from `proxy_e2e_test.go` (client netstack `10.2.0.2`, server netstack `10.2.0.1`). The **server netstack hosts a fake NAT-PMP responder and plays the external peer**; the relay runs on the **client netstack**; a **real OS loopback** echo is the local app.

- [ ] **Step 1: Write the test** (model on `newE2EHarness`; mirror its keepalive-after-both-up + quiescent cleanup to avoid the gVisor close race):
  - **NAT-PMP half:** on `snet` listen UDP `10.2.0.1:5351` with a fake responder returning external port E. Build `netstackNATPMP{dial: nsNATPMPDialer{n: cnet, localV4: 10.2.0.2}}`, call `addPortMapping("udp",0,0,60)`, assert it returns E — proving the request traversed the tunnel to the gateway and back.
  - **Relay half:** start a real loopback TCP+UDP echo (note its real port); `rel := proxy.New(nsListener{cnet,10.2.0.2}, <HostDialer rewriting 127.0.0.1:E → echo's real port>, logf)`; `rel.Retarget(E)`. From `snet` dial `10.2.0.2:E` (`DialTCPAddrPort`, then `DialUDPAddrPort`), send bytes, assert the echo returns through the relay.
  - `t.Cleanup` closes devices/relay/listeners.
- [ ] **Step 2: Run** `go test ./internal/vpn/ -run PFRelayE2E -race -v` → PASS.
- [ ] **Step 3: Verification gate** on `./internal/vpn/` with `-race`.
- [ ] **Step 4: Commit** — `test(vpn): hermetic E2E — NAT-PMP over netstack + proxy inbound relay`.

---

## Task 8: Surface relay status (IPC → daemon → CLI → TUI → i18n)

**Files:** Modify `internal/ipc/protocol.go`, `internal/daemon/daemon.go`, `cmd/pvpnctl/main.go`, `internal/tui/status.go`, `internal/i18n/locales/en.toml` + `de.toml`; tests in `internal/ipc/protocol_test.go` + keep existing CLI/TUI/i18n tests green.

- [ ] **Step 1 (IPC, TDD):** add `PortForwardLocal string json:"port_forward_local,omitempty"` after `ForwardedProto`. Add a `protocol_test.go` case asserting `omitempty` (absent when empty, present when set), mirroring the existing `TestStatusData*` JSON test.
- [ ] **Step 2 (daemon):** at daemon.go:577 (inside the connected guard, where `ForwardedPort/Proto` are set) add `data.PortForwardLocal = conn.PortForwardLocalStatus()` (returns "" outside proxy, so no mode branch).
- [ ] **Step 3 (CLI):** in `cmdStatus` (`cmd/pvpnctl/main.go:129–164`) there is currently **no** forwarded-port line (only `--json` has it). **Add** `Port forward:  <port> (<proto>)` when `ForwardedPort != 0`, and append the relay hint: `— relaying to 127.0.0.1:<port>` (StatusRelaying) or `— nothing listening on 127.0.0.1:<port>` (StatusNoLocalListener). Extend `main_test.go` if status output is table-tested.
- [ ] **Step 4 (TUI):** in `internal/tui/status.go` add `portForwardLocal string`; set/reset it at **every** forwarded-port spot — set at 64, 115, 227, 287; reset at 74 — and render the hint under the forwarded-port line (status.go:357–360).
- [ ] **Step 5 (i18n):** add `status.pf_relaying` + `status.pf_no_local` (recognised `status.` prefix) to `en.toml` **and `de.toml`** (`TestGermanComplete`, i18n_test.go:100, requires de to contain every en key); fr/others optional. Keep the parity test green.
- [ ] **Step 6: Green** — `go test ./...`.
- [ ] **Step 7: Verification gate** on ipc, daemon, tui, cmd/pvpnctl, i18n.
- [ ] **Step 8: Commit** — `feat(status): surface proxy-mode port-forward relay health (IPC/CLI/TUI)`.

---

## Task 9: Documentation + close out M4

**Files:** Modify `README.md`, `docs/usage.md`, `docs/architecture.md`, `todo.md`.

- [ ] **Step 1 (README/usage):** document proxy-mode port forwarding end-to-end: it now obtains a port and relays inbound to `127.0.0.1:P`; set your client to the reported port (same as tunnel mode). Add the **qBittorrent note** (host app sees every peer as `127.0.0.1` → enable "allow multiple connections from the same IP"). Document the `pvpnctl status` "nothing listening on 127.0.0.1:P" hint.
- [ ] **Step 2 (architecture):** add "Port forwarding (proxy mode)": NAT-PMP driven through the netstack (injectable transport; tunnel mode still uses the host network); relay listens on the netstack at E and forwards TCP (per-conn) + UDP (per-peer NAT, 60s idle) to `127.0.0.1:E`; driven by `PortForwarder.onPort`.
- [ ] **Step 3 (todo):** mark **M4 ✅ done**; note hermetic coverage (incl. NAT-PMP-over-netstack via fake responder) and that live P2P-server verification + an external prober remain an optional real-device check (G1(b)).
- [ ] **Step 4:** run the gate once more.
- [ ] **Step 5: Commit** — `docs(m4): document proxy-mode port forwarding; mark M4 complete`.

---

## Final review

After all tasks: dispatch a whole-branch review (`superpowers-extended-cc:code-reviewer` / `/code-review`), confirm both-GOOS build/vet/test/lint green, open PR `feat/m4-port-forwarding → main`, merge only on green CI (both `build` and `build-macos`), per `todo.md` conventions.

## Notes / risks
- **NAT-PMP reachability in proxy mode:** the netstack routes `0.0.0.0/0` through the peer, so a netstack UDP socket can reach `10.2.0.1:5351`. The hermetic test (Task 7) proves this against a fake responder.
- **`internal=0` is load-bearing** (portforward.go `natPMPInternalPort` comment): Proton maps external→the same port on the client side. Keep it 0 in both transports; the relay listens on E == the external port == the client-side port.
- **Lock discipline:** never hold `PortForwarder.mu` across `onPort`, nor `Relay`'s lifecycle mutex across `wg.Wait()`/I/O; per-generation WaitGroup (review #4).
- **UDP "nothing listening"** is TCP-driven only (UDP connect never fails), matching spec §11.
- **No IPv6 inbound:** mirror the IPv4-only proxy path.
- **Tunnel mode untouched:** the only `portforward.go` runtime change is routing calls through an interface whose default is today's host client; prove via unchanged `pf_timing_test.go`.
