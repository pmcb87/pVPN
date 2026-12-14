# M1 — Proxy mode Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers-extended-cc:subagent-driven-development to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add a userspace **proxy mode** — SOCKS5 + HTTP proxies over an in-process WireGuard tunnel on a gVisor netstack — usable on both Linux and macOS, with zero change to existing (tunnel-mode) Linux behaviour.

**Architecture:** A new netstack-backed `Tunnel` (wireguard-go on `tun/netstack`, outer transport = host UDP for WireGuard or `stealth.TLSBind` for Stealth) exposes a `*netstack.Net` dialer. A new `internal/proxy` package serves SOCKS5 (RFC 1928) and HTTP proxies that dial exclusively through that netstack `Net`, so nothing proxied touches the host network. `vpn.Connection` gains a `mode` attribute (`tunnel` default, `proxy`); in proxy mode `doConnect` skips the router, DNS backend, sysctl hardening, kill switch and local agent, determines "connected" from a UAPI handshake + a DNS probe through the tunnel, keeps proxy listeners bound across reconnects, and fails proxy requests (SOCKS5 `0x01` / HTTP `502`) while the tunnel is down. Mode is plumbed through config (`[connection] mode`, `[proxy]`), IPC, CLI (`--mode`) and the TUI. Separately, the darwin platform gaps that block a macOS daemon connect are filled: `kern.uuid` session key and real routing-table `hasDefaultRoute`/`WaitForDefaultRoute`.

**Tech Stack:** Go 1.26; `golang.zx2c4.com/wireguard` (device, `tun/netstack`, `conn`, `conn/bindtest`), gVisor netstack (transitive); `golang.org/x/net/route` (darwin routing); `golang.org/x/sys/unix` (darwin sysctl). TOML config (BurntSushi). Bubble Tea TUI.

**Reference:** The design spec `docs/superpowers/specs/2026-12-13-pvpn-macos-and-proxy-mode-design.md` (§6.3–6.5, §7, §12, §14) is authoritative for behaviour. Each implementer is given its task text in full; the spec is in the repo for detail.

**Invariants (every task):**
- **Zero Linux tunnel-mode behaviour change.** The shared `doConnect`/`teardown`/reconnect code must behave identically when `mode == "tunnel"`. Verified by the existing Linux suite (`go test ./...`, `-race`) + `golangci-lint`.
- Dual-OS gate: `GOOS=darwin GOARCH=arm64 go build ./... && go vet ./...` clean; Linux container `go build/vet/test/-race` green; `gofmt` + `golangci-lint` clean; `go mod tidy` leaves go.mod/go.sum unchanged (commit them tidy).
- New darwin stubs/impls keep `// M1:`/`// M2:` successor notes where relevant.
- Proxy listen addresses must be loopback; a non-loopback address fails the proxy connect with an error naming the config key (D12).

---

## File structure

**New:**
- `internal/vpn/netstacktunnel.go` (no build tag) — `netstackTunnel` (implements `Tunnel`; adds `Net() *netstack.Net`), its own UAPI builder + Stats parser, `newNetstackTunnel(protocol string, onLog func(string)) (*netstackTunnel, error)`.
- `internal/proxy/dialer.go` — the narrow `Dialer` interface the proxy needs (TCP dial, UDP dial, host lookup) + a `DialerProvider` (returns the live dialer or nil).
- `internal/proxy/socks5.go`, `internal/proxy/socks5_test.go` — SOCKS5 server.
- `internal/proxy/http.go`, `internal/proxy/http_test.go` — HTTP proxy server.
- `internal/proxy/server.go`, `internal/proxy/server_test.go` — listener manager (bind/validate/serve/close).
- `internal/proxy/e2e_test.go` — hermetic end-to-end test (bindtest + two netstack devices + fake server).
- `internal/vpn/netstackdialer.go` (no build tag) — adapter exposing a `*netstack.Net` as `proxy.Dialer`.
- `internal/api/machineid_linux.go`, `internal/api/machineid_darwin.go` — per-OS machine id for the session key.
- `dist/com.github.yourdoritos.pvpnd.plist` — launchd daemon.
- `docs/architecture.md`, `docs/usage.md` — thorough docs.

**Modified:**
- `internal/vpn/tunnel.go` — `TunnelConfig` gains `MTU int`, `DNS []string`.
- `internal/vpn/connection.go` — `mode`/`lastMode`; proxy branch; connected-check; proxy-server lifecycle; reconnect/teardown.
- `internal/vpn/connection.go` callers: `internal/daemon/daemon.go`, `internal/tui/app.go`, `cmd/conntest/main.go`.
- `internal/config/config.go` — `ConnectionConfig.Mode`, new `ProxyConfig`, defaults, loopback validation helper.
- `internal/ipc/protocol.go` — `ConnectParams.Mode`, `StatusData.Mode/ProxySOCKS5/ProxyHTTP`; `internal/ipc/client.go` `Connect` signature.
- `cmd/pvpnctl/main.go` — `--mode` flag + status output.
- `internal/tui/settings.go`, `internal/tui/status.go`, `internal/tui/app.go`, `internal/i18n/locales/{en,de,fr}.toml`.
- `internal/daemon/daemon.go` — mode resolution, proxy-mode skips (`DetectBackend`, `VerifyKillSwitch`), status fields.
- `internal/api/session.go` — `deriveKey` → per-OS `machineID()`.
- `internal/vpn/defaultroute_darwin.go` — real implementation.
- `install.sh`, `uninstall.sh`, `README.md`, `todo.md`.
- `go.mod`, `go.sum` — netstack/gvisor requires (added by the first netstack import).

---

## Phase A — netstack tunnel

## Task 1: Netstack proxy tunnel

**Files:**
- Modify: `internal/vpn/tunnel.go` (add `MTU int`, `DNS []string` to `TunnelConfig`)
- Create: `internal/vpn/netstacktunnel.go` (no build tag)
- Create: `internal/vpn/netstacktunnel_test.go`
- Modify: `go.mod`, `go.sum`

**Context:** `StealthManager` (internal/stealth) is the template for a userspace wireguard-go device: `device.NewDevice(tunDev, bind, logger)` + `wgDev.IpcSet(uapi)` + `wgDev.Up()`, with Stats read from `wgDev.IpcGetOperation`. The netstack variant replaces the TUN with `netstack.CreateNetTUN([10.2.0.2],[dns],mtu)` (returns `tun.Device` + `*netstack.Net`) and keeps the outer transport as a `conn.Bind`: `conn.NewDefaultBind()` for WireGuard (host UDP to `endpoint`), or `stealth.NewTLSBind(serverIP, port, sni)` for Stealth. Do NOT set `fwmark` in the UAPI (netstack has no socket to mark).

**Steps:**
- [ ] **Step 1:** Add to `TunnelConfig` in tunnel.go: `MTU int // 0 = per-protocol default` and `DNS []string // in-tunnel resolver(s); default 10.2.0.1`. No other change; existing tunnels ignore these (Linux behaviour unchanged).
- [ ] **Step 2:** Create `netstacktunnel.go`:
  - `type netstackTunnel struct { tunDev tun.Device; wgDev *device.Device; net *netstack.Net; bind conn.Bind; onLog func(string) }`.
  - `func newNetstackTunnel(protocol string, onLog func(string)) (*netstackTunnel, error)` — returns an empty manager (device built in `Up`, which has the config). Store `onLog`.
  - `func (t *netstackTunnel) Up(cfg *TunnelConfig) error`:
    - `mtu := cfg.MTU; if mtu == 0 { mtu = 1420; if cfg.Protocol == "stealth" { mtu = stealth.DefaultMTU } }`.
    - Parse the local address from `cfg.Address` (`10.2.0.2/32` → `netip.Addr` 10.2.0.2) and DNS from `cfg.DNS` (default `[]netip.Addr{10.2.0.1}`).
    - `tunDev, netDev, err := netstack.CreateNetTUN([]netip.Addr{local}, dns, mtu)`.
    - Choose bind: stealth → `stealth.NewTLSBind(cfg.ServerIP, cfg.Port, cfg.SNI)`; else `conn.NewDefaultBind()`.
    - `wgDev := device.NewDevice(tunDev, bind, device.NewLogger(device.LogLevelError, "wg-proxy: "))`.
    - Build UAPI (own helper; see Step 3) and `wgDev.IpcSet(uapi)`, then `wgDev.Up()`. Store fields.
  - `func (t *netstackTunnel) Net() *netstack.Net { return t.net }`.
  - `Down() error` / `Close() error` → bring device down / close device (goroutine + 5s timeout like stealth.cleanup), close bind, close tunDev. `InterfaceName() string { return "" }`. `IfIndex() int { return 0 }`.
  - `Stats() (*PeerStats, error)` — `wgDev.IpcGetOperation`, parse `rx_bytes`/`tx_bytes`/`last_handshake_time_sec` (own parser; same format stealth uses).
  - `var _ Tunnel = (*netstackTunnel)(nil)`.
  - **Step 2 (UAPI helper):** UAPI builder (local helper) — hex-encode keys (reuse the base64→hex approach; if stealth's `base64ToHex`/`DecodeWGKey` is unexported, duplicate a small helper here), fields: `private_key`, `public_key`, `endpoint` (`cfg.Endpoint` for WG; for stealth the TLSBind ignores endpoint addr but set `endpoint=<serverIP>:<port>` so wireguard-go has a peer endpoint), `allowed_ip=0.0.0.0/0`, `persistent_keepalive_interval=25`. **No `fwmark`.**
- [ ] **Step 3 (deps):** Run `go mod tidy`; commit the resulting go.mod/go.sum (adds `gvisor.dev/gvisor` et al.). Confirm `go build ./...` on both OSes.
- [ ] **Step 4 (test):** `netstacktunnel_test.go` — `newNetstackTunnel("wireguard", nil)` then `Up` a config with a dummy peer (no real server); assert `Net() != nil`, `InterfaceName()==""`, `IfIndex()==0`, `Stats()` returns a `*PeerStats` (zero handshake) without error; `Close()` is clean. (Real handshake is covered by the E2E task.) Keep the test hermetic (no network).
- [ ] **Step 5:** Verify dual-OS build/vet, Linux suite, gofmt, golangci-lint, `go mod tidy` clean. Commit.

**Review:** substantive (two-stage).

---

## Phase B — proxy package

## Task 2: Proxy Dialer interface + SOCKS5 server

**Files:** Create `internal/proxy/dialer.go`, `internal/proxy/socks5.go`, `internal/proxy/socks5_test.go`.

**Context:** SOCKS5 = RFC 1928. The proxy dials only through the tunnel. Define a minimal dialer so the proxy does not hard-depend on netstack.

**Steps:**
- [ ] **Step 1 (dialer.go):**
  ```go
  type Dialer interface {
      DialContext(ctx context.Context, network, address string) (net.Conn, error) // tcp
      DialUDP() (net.PacketConn, error)       // a tunnel-side UDP socket for relaying
      LookupHost(ctx context.Context, host string) ([]string, error)
  }
  // DialerProvider returns the live Dialer, or nil when the tunnel is down.
  type DialerProvider func() Dialer
  ```
- [ ] **Step 2 (socks5.go):** `ServeSOCKS5Conn(ctx, c net.Conn, dp DialerProvider)` handling one client connection:
  - Greeting: accept only the no-auth method (`0x00`); reject others (`0xFF`).
  - Request: VER=5. If `dp()==nil` → reply `0x01` (general failure) and close.
  - `CONNECT` (0x01): IPv4 (0x01) or domain (0x03) target → `dp().DialContext(ctx,"tcp",host:port)`; domain names are passed as names (resolved tunnel-side). On success reply `0x00` + bound addr `0.0.0.0:0`, then bidirectional copy. IPv6 (0x04) target → reply `0x08` (address type not supported). Dial error → `0x01`.
  - `UDP ASSOCIATE` (0x03): bind a tunnel-side UDP relay via `dp().DialUDP()`; reply with the local UDP relay address the client should send to (a loopback UDP socket the server owns); relay datagrams between the client and tunnel, resolving domain targets tunnel-side; IPv6 target → drop/`0x08` semantics. Keep the association for the lifetime of the TCP control connection.
  - `BIND` (0x02) → reply `0x07` (command not supported).
  - Provide `encodeReply(rep byte, addr net.Addr) []byte` and request/greeting parsers as small testable functions.
- [ ] **Step 3 (tests):** table-driven tests with in-memory `net.Pipe` conns + a fake `Dialer`: no-auth negotiation; CONNECT to IPv4 and to a domain (fake dialer records the host); IPv6 → `0x08`; BIND → `0x07`; `dp()==nil` → `0x01`; a basic UDP ASSOCIATE echo through the fake dialer. Assert exact reply bytes.

**Review:** substantive (two-stage).

## Task 3: HTTP proxy server

**Files:** Create `internal/proxy/http.go`, `internal/proxy/http_test.go`.

**Steps:**
- [ ] **Step 1:** `ServeHTTPConn(ctx, c net.Conn, dp DialerProvider)` (or an `http.Handler` served over the listener):
  - `CONNECT host:port` → if `dp()==nil` reply `502`; else `dp().DialContext(ctx,"tcp",host:port)`, reply `200 Connection established`, bidirectional copy.
  - Plain HTTP with absolute-URI (`GET http://host/...`) → dial host tunnel-side, forward the request, stream the response. Strip hop-by-hop headers (`Proxy-Connection`, etc.).
  - Tunnel down → `502 Bad Gateway`.
- [ ] **Step 2 (tests):** `net.Pipe` + fake dialer: CONNECT success + 502-when-down; absolute-URI GET forwarded to the fake dialer (assert the dialed host and that the response streams back).

**Review:** substantive (two-stage).

## Task 4: Proxy Server (listeners + lifecycle)

**Files:** Create `internal/proxy/server.go`, `internal/proxy/server_test.go`.

**Steps:**
- [ ] **Step 1:** `type Config struct { SOCKS5Listen, HTTPListen string }` and `type Server struct {...}`.
  - `func New(cfg Config, dp DialerProvider, onLog func(string)) (*Server, error)`:
    - Validate each non-empty address is loopback (resolve host; must be 127.0.0.0/8 or ::1). Non-loopback → error naming the key: `"proxy.socks5_listen must be a loopback address"` / `http_listen`.
    - Bind the SOCKS5 listener (required) and the HTTP listener (if `HTTPListen != ""`). Bind failure → error `"<addr> is already in use (proxy.socks5_listen)"` (or http) per §12. If one bind fails, close the other and return the error.
    - Spawn accept loops dispatching to `ServeSOCKS5Conn` / `ServeHTTPConn` with `dp`.
  - `func (s *Server) Addrs() (socks5, http string)` — the actually-bound addresses (for status).
  - `func (s *Server) Close() error` — stop accept loops, close listeners.
- [ ] **Step 2 (tests):** bind two ephemeral loopback ports and connect a raw client through each (minimal SOCKS5 CONNECT + HTTP CONNECT via a fake dialer); non-loopback address → error naming the key; a second `New` on a held port → "already in use" error naming the key; `Close` releases the ports.

**Review:** substantive (two-stage).

---

## Phase C — mode plumbing

## Task 5: Config — connection mode + `[proxy]` section

**Files:** Modify `internal/config/config.go`; tests in `internal/config/config_test.go` (or a new `proxy_test.go`).

**Steps:**
- [ ] `ConnectionConfig` gains `Mode string \`toml:"mode"\``. `DefaultConfig()` sets `Mode: "tunnel"`.
- [ ] New `type ProxyConfig struct { Socks5Listen string \`toml:"socks5_listen"\`; HTTPListen string \`toml:"http_listen"\` }` and `Config.Proxy ProxyConfig \`toml:"proxy"\``. `DefaultConfig()` sets `Socks5Listen: "127.0.0.1:1080"`, `HTTPListen: "127.0.0.1:3128"`.
- [ ] A validation helper `func (c ProxyConfig) Validate() error` (loopback-only, non-empty SOCKS5) — reused by the daemon proxy connect. Tests: defaults present; TOML round-trip; validation accepts loopback, rejects non-loopback naming the key.

**Review:** light (self-verify + spec review only).

## Task 6: IPC — mode + proxy status fields

**Files:** Modify `internal/ipc/protocol.go`, `internal/ipc/client.go`, `internal/ipc/protocol_test.go`; callers `cmd/pvpnctl/main.go`, `internal/tui/app.go`.

**Steps:**
- [ ] `ConnectParams.Mode string \`json:"mode,omitempty"\``.
- [ ] `StatusData`: `Mode string \`json:"mode,omitempty"\``, `ProxySOCKS5 string \`json:"proxy_socks5,omitempty"\``, `ProxyHTTP string \`json:"proxy_http,omitempty"\``.
- [ ] `ipc.Client.Connect(server, protocol, mode string) error` (add `mode`); update both call sites to pass `""` (config default) for now; CLI will pass a real value in Task 7.
- [ ] Extend `protocol_test.go` round-trip for the new fields. Keep `omitempty` so existing JSON is unaffected.

**Review:** light.

## Task 7: CLI `--mode`

**Files:** Modify `cmd/pvpnctl/main.go`.

**Steps:**
- [ ] In `cmdConnect`, parse `--mode <proxy|tunnel>` (mirror `--protocol`); validate value; pass to `client.Connect(server, protocol, mode)`.
- [ ] `usage()` documents `--mode proxy|tunnel`.
- [ ] `cmdStatus`: when connected and `data.Mode=="proxy"`, print a "Proxy" block with `SOCKS5: <addr>`, `HTTP: <addr>`, the `socks5h://` hint, and `Kill switch: n/a (proxy mode)` (§6.3); show `Mode:` for any connected state.

**Review:** light.

## Task 8: TUI — mode setting + proxy status

**Files:** Modify `internal/tui/settings.go`, `internal/tui/status.go`, `internal/tui/app.go`, `internal/i18n/locales/{en,de,fr}.toml`.

**Steps:**
- [ ] settings.go: add `{label:"settings.mode", key:"mode", kind:"choice", choices:["mode.tunnel","mode.proxy"]}` after protocol; handle `"mode"` in `toggleSetting`, `adjustSetting`, `getSettingValue`; persist via the existing `s`-key save path (writes `cfg.Connection.Mode`).
- [ ] status.go: add `mode`, `proxySocks5`, `proxyHTTP` to `StatusModel`; populate in `SetConnectedFromDaemon`; in `viewConnected` add a "Mode" row and, when proxy, a proxy section (SOCKS5/HTTP addrs + `socks5h://` hint, and a `Kill switch: n/a (proxy mode)` indication per §6.3) before the traffic block; add the new label keys to `statusLabelKeys`.
- [ ] app.go `connectDaemon`: pass `""` as mode (daemon uses config default).
- [ ] Add i18n keys to en/de/fr (`settings.mode`, `mode.tunnel`, `mode.proxy`, status labels, proxy hint). Respect `i18n_test.go` parity + width limits.

**Review:** medium (spec + quality; i18n parity test must pass).

---

## Phase D — connection flow + daemon

## Task 9a: Connection — mode attribute + proxy connect path + connected-check

**Files:** Modify `internal/vpn/connection.go`; create `internal/vpn/netstackdialer.go`; `internal/vpn/connection_test.go` additions.

**Steps:**
- [ ] Add fields: `mode string`, `lastMode string`, `proxy *proxy.Server`, `proxyTun *netstackTunnel`. Add `func (c *Connection) Mode() string`. Add `mode` as the final param of `Connect(...)`; set `c.mode`/`c.lastMode` at the top. Thread `mode` into `connectSmart`/`connectWithProtocol`/`doConnect` (add trailing `mode string` param, or read `c.mode` inside — prefer reading `c.mode` to keep signatures stable; set it before dispatch).
- [ ] `netstackdialer.go`: adapter `type nsDialer struct { n *netstack.Net }` implementing `proxy.Dialer` (`DialContext` → `n.DialContext`; `DialUDP` → wrap `n.DialUDPAddrPort`/`ListenUDP`; `LookupHost` → `n.LookupContextHost`). `var _ proxy.Dialer = (*nsDialer)(nil)`.
- [ ] Add helper `func (c *Connection) currentNet() *netstack.Net` returning the live netstack tunnel's `Net()` or nil when no proxy tunnel is up (used by the dialer provider in Task 9b).
- [ ] In `doConnect`, branch at the very start: `if c.mode == "proxy" { return c.doConnectProxy(...) }` — keep the existing tunnel-mode body **unchanged** below that branch (zero Linux behaviour change).
- [ ] `doConnectProxy(ctx, server, kp, cert, certFeatures, protocol, customDNS, laTimeouts...)`:
  1. Clear any kill switch: `clearLeftoverKillSwitch()`; `c.ks = nil`. (No sysctl, no router, no DNS backend, no local agent, no port forwarding.)
  2. Build the netstack tunnel for `protocol` (wireguard/stealth) via `newNetstackTunnel`; `Up` a `TunnelConfig` with keys/peer/endpoint/`Address: DefaultVPNAddress`/`DNS: dnsServers`/`Protocol`. For stealth, set `ServerIP`/`Port`/`SNI` and resolve the stealth port exactly as tunnel mode does. Store in `c.proxyTun` and in `c.wg`/`c.stealthMgr` (as `Tunnel`, so `Stats()`/`teardown()` work unchanged).
  3. Connected-check (replaces `la.WaitConnected`): `proxyConnected(ctx, c.proxyTun, timeout)` — loop until (`Stats().LastHandshake` non-zero) **and** a `LookupHost(ctx, <fixed name>)` through the netstack succeeds, or the timeout elapses. Reuse the existing timeout value: `smart` fallback passes the 5s window; explicit protocol uses the passed-in `laTimeouts[0]` (defaulting to 15s exactly as the tunnel-mode path does) — do not introduce a new literal. The DNS probe triggers the handshake. On timeout return an error so `connectSmart` falls back WG→Stealth.
  4. On success set `c.info` (State connected, mode proxy, server fields) and start/refresh the proxy server (Task 9b wires the server lifecycle — here, set the live dialer).
- [ ] `proxyConnected` is a small, unit-testable function (inject a fake stats+lookup in tests).
- [ ] Keep `Stats()` working (netstack tunnel stored in `wg`/`stealthMgr`).

**Review:** substantive (two-stage) + explicit Linux-parity check (the tunnel-mode path byte-identical).

## Task 9b: Connection — proxy server lifecycle, reconnect, teardown

**Files:** Modify `internal/vpn/connection.go`.

**Steps:**
- [ ] Proxy server created once per proxy session (first `doConnectProxy`): `proxy.New(proxy.Config{...from config...}, dialerProvider, c.onLog)`. The provider returns `nsDialer{c.currentNet()}` when a netstack tunnel is up, else nil. Store `c.proxy`. On a bind error, fail the connect with the §12 message (don't fall back). On reconnect, **do not** rebind — keep `c.proxy`; just swap the live tunnel so the provider returns the new dialer (or nil while down).
- [ ] The proxy config (listen addresses) must reach `Connection`. Add listen addresses to the proxy branch's inputs (pass `proxy.Config` into `Connect`, or store on `Connection` via a setter the daemon calls). Prefer: `Connect` gains the proxy listen addresses only in proxy mode — simplest is a `SetProxyConfig(socks5, http string)` setter the daemon calls before `Connect` when mode==proxy.
- [ ] `teardown`: when a proxy session, after tearing down the netstack tunnel, set the dialer provider to nil; close `c.proxy` **only on full disconnect** (not on reconnect — distinguish via the existing `keepKillSwitch`-style signal or a dedicated flag). Netstack tunnel teardown reuses the `wg`/`stealthMgr` paths (`IfIndex()==0` already skips the DNS revert).
- [ ] Reconnect: `doReconnect`/`reconnectAttempt` set `c.mode = c.lastMode` and rebuild the netstack tunnel; `waitForNetwork` still applies (needs darwin `WaitForDefaultRoute`, Task 13). Failure behaviour §7.6: while reconnecting the provider returns nil → SOCKS5 `0x01` / HTTP `502`.
- [ ] Add `func (c *Connection) ProxyAddrs() (socks5, http string)` delegating to `c.proxy.Addrs()` (return empty strings when `c.proxy == nil`). The daemon status handler (Task 10) calls this to fill `StatusData.ProxySOCKS5/ProxyHTTP`.
- [ ] Update the three `Connect` call sites (`daemon.go`, `tui/app.go`, `cmd/conntest/main.go`) for the new signature (mode + proxy config where relevant).

**Review:** substantive (two-stage) + Linux-parity check.

## Task 10: Daemon wiring

**Files:** Modify `internal/daemon/daemon.go`.

**Steps:**
- [ ] `cmdConnect`: resolve `mode := p.Mode; if mode=="" { mode = d.cfg.Connection.Mode }` (after `Reload`); validate; pass to `doConnect(server, protocol, mode)`. `doAutoConnect` uses `d.cfg.Connection.Mode`.
- [ ] `doConnect(server, protocol, mode string)`:
  - Proxy mode: skip `network.DetectBackend()` (use a nil/`DirectBackend` — the connection won't call it); validate `d.cfg.Proxy` (loopback) and call `conn.SetProxyConfig(...)` before `conn.Connect(...)`; **skip the `VerifyKillSwitch()` block** (kill switch is n/a); still call `vpn.WaitForDefaultRoute` (now real on darwin). Pass `mode` into `conn.Connect`.
  - Tunnel mode: unchanged.
- [ ] `cmdStatus`: set `data.Mode = conn.Mode()`; when proxy, `data.ProxySOCKS5/ProxyHTTP` from `conn.ProxyAddrs()`.
- [ ] `cmdSettings`: the live `SetKillSwitch` change is a no-op when `conn.Mode()=="proxy"`.

**Review:** substantive (two-stage).

---

## Phase E — end-to-end test

## Task 11: Hermetic proxy end-to-end test

**Files:** Create `internal/proxy/e2e_test.go` (or `internal/vpn/proxy_e2e_test.go` if it needs unexported tunnel internals; prefer a black-box test in `internal/proxy` using an exported test helper, else `internal/vpn`).

**Steps:**
- [ ] Build the §14 harness: `bindtest.NewChannelBinds()` gives two connected `conn.Bind`s. Create two `netstack.CreateNetTUN` devices — a **client** (10.2.0.2) and a **fake server** (10.2.0.1) — each a wireguard-go `device.Device` using one side of the channel bind, configured as WG peers of each other (generate a keypair per side; set `allowed_ip` appropriately). Bring both up; the handshake completes in memory.
- [ ] On the server netstack: run a TCP echo listener, a UDP echo listener, and a tiny DNS responder (answer a fixed name → the server address) using `golang.org/x/net/dns/dnsmessage`.
- [ ] Wrap the client device's `*netstack.Net` as a `proxy.Dialer`; start `proxy.Server` on ephemeral loopback ports.
- [ ] Drive a **real** SOCKS5 client (e.g. `golang.org/x/net/proxy` SOCKS5, or hand-rolled) through the SOCKS5 listener: CONNECT to the echo server by IP and by domain name (resolved tunnel-side); UDP ASSOCIATE echo; assert IPv6 target → `0x08`.
- [ ] Drive an HTTP client (`http.Transport` with `Proxy`) for CONNECT and absolute-URI; assert success.
- [ ] Assert the connected-check passes (handshake + DNS probe) and the failure case: tear the tunnel down (provider → nil) and assert SOCKS5 `0x01` and HTTP `502`.
- [ ] Must run on both OSes with no root and no external network. Add to CI via the existing `go test ./...`.

**Review:** substantive (two-stage); this is the primary M1 correctness gate.

---

## Phase F — darwin platform

## Task 12: Session key from `kern.uuid` on macOS

**Files:** Modify `internal/api/session.go`; create `internal/api/machineid_linux.go`, `internal/api/machineid_darwin.go`; `internal/api/session_darwin_test.go` (or shared test).

**Steps:**
- [ ] Extract `func machineID() ([]byte, error)`; `deriveKey` calls it. Linux file: read `/etc/machine-id` (verbatim current behaviour). Darwin file: `unix.Sysctl("kern.uuid")` → bytes. Neutralise the Linux-specific error strings (no "is this a Linux system?" / "machine-id changed" wording on darwin; keep Linux wording on Linux or make it OS-neutral).
- [ ] Test: darwin test asserts `machineID()` returns non-empty and is stable across calls (runs on the macOS CI runner / this Mac). Linux path unchanged (existing tests).

**Review:** light-medium (spec + quality; it changes session-key plumbing — verify Linux key is byte-identical).

## Task 13: Real darwin default-route detection

**Files:** Modify `internal/vpn/defaultroute_darwin.go`; create `internal/vpn/defaultroute_darwin_test.go`.

**Steps:**
- [ ] Implement `hasDefaultRoute() bool` using `golang.org/x/net/route` (`route.FetchRIB(syscall.AF_UNSPEC, route.RIBTypeRoute, 0)` → `route.ParseRIB` → scan for a `*route.RouteMessage` whose destination is the default (0.0.0.0/0 or ::/0) with a gateway). `WaitForDefaultRoute(ctx, timeout)` polls `hasDefaultRoute` like the Linux version (same cadence/return semantics). Keep the `// M1` comment replaced by an accurate doc comment.
- [ ] Test: on darwin assert `hasDefaultRoute()` is true on a normally-networked machine (guard with a skip if offline), and `WaitForDefaultRoute` returns promptly. Keep it non-flaky.

**Review:** substantive (two-stage) — darwin networking correctness.

---

## Phase G — packaging + docs

## Task 14: launchd + install/uninstall macOS branch

**Files:** Create `dist/com.github.yourdoritos.pvpnd.plist`; modify `install.sh`, `uninstall.sh`.

**Steps:**
- [ ] Add the launchd plist (Label `com.github.yourdoritos.pvpnd`, `ProgramArguments`=`/usr/local/bin/pvpnd`, `RunAtLoad`, `KeepAlive`, `StandardErrorPath`/`StandardOutPath`=`/Library/Logs/pvpn/pvpnd.log`).
- [ ] `install.sh`: replace the hard Linux gate with an OS case; macOS branch: `shasum -a 256`, `sed -i ''`, `dseditgroup -o create pvpn` + add user, dirs `/Library/Application Support/pvpn` + `/Library/Logs/pvpn`, `pvpn-darwin-${GOARCH}` assets, install the plist + `launchctl bootstrap system`. Skip preboot/time-sync units on macOS. Keep the Linux path byte-identical.
- [ ] `uninstall.sh`: macOS branch — `launchctl bootout`, remove plist, `dseditgroup -o delete pvpn`, purge `/Library/Application Support/pvpn`, loop `/Users/*`. Keep Linux path unchanged.
- [ ] (No automated test; shell. Lint with `bash -n`. Real install verification is a morning manual item.)

**Review:** light (self-verify `bash -n`; spec review for correctness).

## Task 15: Documentation — README, architecture, usage; todo upkeep

**Files:** Modify `README.md`, `todo.md`; create `docs/architecture.md`, `docs/usage.md`.

**Steps:**
- [ ] `docs/architecture.md`: processes (pvpnd/pvpn/pvpnctl, IPC), the platform layer (Tunnel/Router/KillSwitch/netEvents interfaces, per-OS build-tagged files), connection modes (tunnel vs proxy), the proxy data path (netstack + SOCKS5/HTTP + DNS-through-tunnel), reconnect/kill-switch model. Describe what exists now; mark M2+ pieces as planned.
- [ ] `docs/usage.md`: install (Linux + macOS), config file (`[connection] mode`, `[proxy]`), connecting in tunnel vs proxy mode (CLI `--mode`, TUI), using the proxy (`socks5h://` for DNS-through-tunnel; browser/CLI examples), kill switch (tunnel only), troubleshooting. Clearly state current status (macOS proxy mode = M1; macOS full tunnel = M2 planned).
- [ ] `README.md`: update the intro to note macOS support + proxy mode (status-accurate), a quickstart, and links to `docs/`. Do not claim unimplemented features as done.
- [ ] Update `todo.md` to check off completed M1 items.

**Review:** light (spec review for accuracy — must not overclaim).

---

## Deferred / needs live verification (not in this plan)
- **G1** (Secure Core exit IP, NetShield block, NAT-PMP on P2P) — needs a real Proton account + network; staged, flagged in `todo.md`. If G1(c) fails, the go-vpn-lib dialer patch (§7.4) is a follow-up.
- Port forwarding in proxy mode (M4). Port forwarding is **not** started in proxy mode in M1.
- macOS full tunnel mode (M2) — darwin tunnel-mode `Tunnel`/`Router`/`KillSwitch` stay `ErrUnsupported`; only proxy mode works on macOS after M1.
- Pre-existing daemon data race (signal handler vs `Run()` monitor assignment) — hardening pass.
