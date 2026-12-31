# pVPN fork — TODO & ideas

Living tracker for the macOS + proxy-mode + profiles work on `pmcb87/pVPN`.
Design spec: `docs/superpowers/specs/2026-12-13-pvpn-macos-and-proxy-mode-design.md`.
Last updated: 2026-12-31 (M0–M4 + Richer TUI Tier 1 merged; code-review via PR #11; live-probed IPs via PR #14; tunnel VPN-IP fix via PR #15; whole-fork `/code-review max` hardening backlog opened — see section below).

## Status at a glance
- **M0 — platform layer: ✅ DONE & merged** (PR #1). Whole module builds on macOS; zero Linux behaviour change; `build-macos` CI job green. No darwin runtime VPN behaviour yet (stubs).
- **M1 — proxy mode: ✅ COMPLETE & MERGED** (PR #2 → `main`, merge commit f2532ec). All 16 plan tasks done + 4 macOS-completeness fixes (admin group, proxy default on macOS, `/etc/pvpn` purge, darwin release assets). Green on Linux + darwin (`-race`), lint clean, hermetic proxy E2E passing. Real-device checks (G1 + install dry-run) still deferred to Patrick.
- **M2 — native macOS full tunnel: ✅ COMPLETE, VERIFIED ON HARDWARE & MERGED** (PR #5 → `main`; originally PR #3, recreated after the stacked base branch was deleted during the M1 merge). All implementation tasks done incl. Task 14 (macOS default flipped proxy→tunnel) and Task 15 docs. utun tunnel, PF_ROUTE routes + IPv6 reject, scutil DNS, pf kill switch, net-change/wake monitors, conflict guard, ForceCleanup, boot re-apply. Green on darwin (`-race`, both arches) + Linux container (`-race`); golangci-lint v2.12.2 clean on **both** Linux and darwin GOOS. **On-device verification 2026-12-14 (Apple silicon, live Proton VPN Plus):** connects, exit IP is Proton (verified LA server), in-tunnel DNS, pf kill switch holds, clean disconnect restores the net, stable 3.5-min hold with zero reconnect churn. Fixing three real-device bugs the local/CI suites missed got it there (each zero-Linux-change): (1) kill switch had no `pass out on utun` → `SetTunnelInterface` + always-clear-on-shutdown (b5f2fce); (2) IPv6 reject routes need a gateway or macOS returns EINVAL (b497f4d); (3) **the loop bug** — `RefreshLAN` followed the tunnel's own default and pinned the server route through the tunnel; `parseDefaultGateway` now skips `utunN` (94d6621). Plus `pvpnd --log-file` + daemon now mirrors OnLog to the log. **macOS now defaults to full tunnel.**
- **M3 — profiles + live stats: ✅ COMPLETE & MERGED** (PR #6 → `main`, merge commit 91612dd). All plan tasks 0–10 done. Green on darwin (both arches) + Linux container, `-race`, golangci-lint v2.12.2 clean on both GOOS, gofmt clean, `go mod tidy` no-op. Pending: the real-device live-daemon checks below.
- **M4 — port forwarding in proxy mode: ✅ COMPLETE & MERGED** (PR #9 → `main`, merge commit c18b5b9). Both halves done — NAT-PMP driven through the netstack (injectable transport; tunnel mode unchanged) + inbound TCP/UDP relay to `127.0.0.1:P`. Green on Linux + darwin (`-race`), lint clean, hermetic E2E passing (drives NAT-PMP over the tunnel via a fake responder + inbound TCP/UDP relay to a loopback app). Merged on local-macOS proof (the `build-macos` CI job was capacity-cancelled, not failed — see the CI + merge-gate note under Conventions). Live real-device checks (G1(b) + a real external-prober / BitTorrent run) remain optional, deferred to Patrick.
- **Richer TUI Tier 1 — ✅ COMPLETE & MERGED** (PR #10 → `main`, merge commit aa6baac). btop-inspired connected Status dashboard (dual-series throughput graph, daemon-only latency sparkline, state-aware footer hotkey bar). TUI-only — no IPC/protocol/daemon change. Full manual walkthrough + screenshot refresh still owed to Patrick (see the Richer TUI section below).
- **Whole-branch code-review + CI hardening — ✅ MERGED** (PR #11 → `main`, merge commit 0eb6bc7, 2026-12-24). Six `/code-review` findings fixed (1 important + 5 nits) + 3 regression tests, verified by a second review pass; the Linux CI job gained a `GOOS=darwin` cross-build/vet/test-compile step. See the dedicated section below.
- **Live-probed Your IP / VPN IP — ✅ MERGED** (PR #14 → `main`, 2026-12-30). The Status panel drops the server's *listed* exit IP (metadata that could differ from the real egress) for two live rows probed via Proton's own `/vpn/v1/location`: **VPN IP** (observed egress) and **Your IP** (real IP; a pre-connect snapshot in tunnel mode, live in proxy mode). Spans api (`GetLocationVia`/probe-exempt cooldown) / ipc (`your_ip`/`vpn_ip`/`ip_stats`) / daemon (async probe loop + self-heal, synchronous pre-connect capture) / tui + i18n. **On-device verified 2026-12-30 (proxy mode, Apple silicon, live Proton VPN Plus):** TUI VPN IP matched the via-proxy browser exit and Your IP matched `curl -4`, both exact. A `/code-review max` pass (2 important display bugs incl. a real-IP-leak guard, 1 pre-existing daemon-crash fix, 9 nits) was fixed and re-reviewed; the re-review caught and fixed one self-heal regression. Green on Linux + darwin (`-race`, both arches), golangci-lint clean on both GOOS, `build-macos` CI job green. Spec/plan under `docs/superpowers/`. Tunnel-mode on-device spot-check still owed (VPN IP live + Your IP `(before connect)`).
- **Tunnel-mode live VPN IP — ✅ MERGED** (PR #15 → `main`, merge commit 573c9c1, 2026-12-31). Tunnel-mode VPN-IP row was stuck at `—`: the post-connect probe reused the keep-alive conn the pre-connect capture opened over the physical NIC, which had no valid path once the tunnel took over routing (stalled, or returned the real IP → rejected by the leak guard). Fix: `Client.CloseIdleConnections()` called from `probeIPsLoop` before the first probe of each connected episode. On-device verified (tunnel): VPN IP matches the through-tunnel browser exit exactly; Your IP shows the pre-connect real addr. This closed the owed tunnel spot-check for the live-IP feature.
- **🔒 Security & hardening backlog — ⏳ IN PROGRESS** (whole-fork `/code-review max`, 2026-12-31). 15 `important` findings + nit tail. Fixing Batch 1 (urgent + security + stability) first, then Batch 2, then nits. **Full tracked list in the dedicated section below.**

## 🔒 Security & hardening backlog — code-review max (2026-12-31)
Whole-fork `/code-review max` (working tree clean, so the whole fork-vs-upstream delta was the target; ~24k lines / 168 files). 15 `important` findings + a nit tail; a representative sample spot-verified against source first-hand (CA expiry decoded, kill-switch non-atomic, macOS live-KS black-hole, Stats nil-deref all confirmed). **Each item is re-verified against the code immediately before its fix.** Order: Batch 1 (urgent + security + stability) → Batch 2 (robustness) → nits.

### Batch 1 — urgent + security + stability (DOING FIRST)
- [x] **#8 ✅ Local Agent CA time-bomb fixed via union trust bundle** (`internal/vpn/localagent.go`; commit 40b3d21). The embedded root expired 2027-02-15; tunnel mode verifies Local Agent mTLS against it → all tunnel connects would fail after. Fixed: `ProtonVPNRootCA` is now the union of the legacy 2017 root + Proton's current 2019 root (→2039) + 2022 intermediate (→2032), fetched from ProtonVPN/local-agent-rs, cross-confirmed byte-identical with android-app, decoded + chain-verified. Union (not replace) so servers still on the old chain keep working; legacy root goes inert on expiry. +test asserting 3 certs, AppendCertsFromPEM accepts, intermediate chains to 2019 root not legacy, bundle outlives 2027. **Next CA expiry to watch: 2022 intermediate 2032-01-12.**
- [x] **#1 ✅ kill switch now an atomic swap** (`internal/vpn/killswitch.go` Enable; commit 1d2c29d). Enable→Disable (nft delete table) then re-applied in a separate nft process → no-drop-policy window every connect/reconnect → cleartext leak. Fixed: single atomic `nft -f -` transaction (add+delete+recreate+seed) via buildEnableScript. (macOS pf pre-flush still to review — pfctl anchor replace is already atomic, see Batch note below.)
- [x] **#2 ✅ preboot KS forward chain added** (`internal/vpn/preboot.go`; commit 1d2c29d). Forwarded container/VM traffic bypassed the KS the whole boot window. Fixed: added the drop-policy forward chain the runtime buildRules has.
- [x] **#3 ✅ NM DNS now fails closed** (`internal/network/nm.go` setDNSViaConfD; commit fa502b6). Was: returned success with no DNS control when another manager owns resolv.conf → plaintext DNS to ISP all session. Fixed: returns an error so the connect aborts, matching direct.go. (Patrick: fail closed.)
- [x] **#4 ✅ macOS live kill-switch black-hole fixed** (`internal/vpn/connection.go` SetKillSwitch; commit 0e75f8f). SetKillSwitch(true) never called SetTunnelInterface → pf dropped utun egress, UI still showed Connected. Fixed: after Enable, SetTunnelInterface(activeTunnelName()) + roll back KS on failure.
- [ ] **#15 🔴 session store group-readable + machine-id-derived key** (`internal/api/session.go:61`). Any admin-group local process can decrypt tokens + Ed25519 key. **DECIDED (Patrick): root-only 0600 + serve login state to the unprivileged TUI over IPC** (so the TUI never reads the file directly).
- [x] **#5 ✅ netstackTunnel.Stats() nil-deref race fixed** (`internal/vpn/netstacktunnel.go`; commit 0e75f8f). Stats()/Net() check-then-deref'd fields cleanup() niled → daemon crash. Fixed: mutex guards the teardown-mutable handles (snapshot under lock in Stats/Net; snapshot+nil under lock then close outside in cleanup) + `-race` regression test. **Note: the sibling instances the reviewer flagged — stealth TLSBind reader/writer, darwinRouter RefreshLAN vs Down — are NOT yet fixed; track as #5b.**
- [x] **#6 ✅ d.cfg data race fixed** (`internal/daemon/daemon.go`; commit a7abd06). Config.Reload's whole-struct overwrite raced the daemon's ~39 d.cfg reads. Fixed: dedicated `cfgMu` leaf RWMutex; all reads via `cfgSnapshot()` (RLock value copy — safe because mutators reassign slices wholesale), reload/modify/save clusters via `withConfig()` (Lock). +`-race` regression test.
- [x] **#7 ✅ disconnect racing connect now honored** (`internal/daemon/daemon.go` cmdDisconnect; commit 743fdef). Was: disconnect in doConnect's d.conn==nil window returned OK no-op → Connected after explicit disconnect. Fixed: cmdDisconnect takes connectMu (same lock order as doConnect).
- [x] **#10 ✅ macOS partial-route leak fixed** (`internal/vpn/router_darwin.go` Up; commit 743fdef). Fixed: Up() rolls back via the idempotent Down() on any writeRoute failure, so a partial plan (e.g. `::/1 reject`) can't orphan.

### Batch 2 — resource leaks / robustness (AFTER Batch 1)
- [ ] **#9** DirectBackend leaves resolv.conf at dead 10.2.0.1 after disconnect (`internal/network/direct.go:72`).
- [ ] **#11** broadcast() blocking write under clientsMu.RLock freezes all push events (`internal/daemon/daemon.go:1317`).
- [ ] **#12** proxy relay no deadlines → goroutine/FD leak per idle half-open conn (`internal/proxy/socks5.go:128`; relay.go untracked relays).
- [ ] **#13** macOS pf enable-ref leaked per reconnect (`internal/vpn/connection.go:389`) — pf left globally enabled. (Known M2 tech-debt.)
- [ ] **#14** IPC client Do() no timeout holding c.mu → hung daemon freezes every client incl. disconnect (`internal/ipc/client.go:105`).

### Nits (triage after Batch 2)
- [ ] Linux killswitch Disable() swallows nft error (returns nil on real failure).
- [ ] sysctl.go hardening not reverted on crash; `old==want` save-guard poisons restore baseline.
- [ ] Reconnect skips post-connect VerifyKillSwitch; Enable clears preboot marker before rewrite (crash window).
- [ ] TUI: duplicate tick/poll loops (no dedup, grow across reconnects); failed connect stuck on "Connecting"; profile-connect errors never render; `servers.go:478` Reload discards unsaved KS toggle; 2FA input echoes cleartext.
- [ ] api: `client.go:724` c.uid read outside mutex; `client.go:612` unbounded io.ReadAll; 2xx body `Code` never checked / Submit2FA discards response; dead CertRefresher (race + Stop deadlock); Logout uses `/auth/v4` (maybe wrong path).
- [ ] daemon `sleep.go:84` unguarded close(m.stop); startup race on sleepMon/netMon/listener if a signal hits in the first µs of Run.
- [ ] IPC has no correlation IDs (FIFO desync risk on phantom respCh); install.sh skips checksum when SHA256SUMS absent; connection.go SetKillSwitch holds c.mu across blocking DNS+exec.

**Not bugs (agreed with review):** stealth `InsecureSkipVerify` is by-design — the outer TLS is obfuscation only; WireGuard's Noise handshake with the pinned server key is the real security.

## M1 — proxy mode (SOCKS5/HTTP over in-process WireGuard on netstack)
Spec §6.3–6.5, §7. Usable result: proxy works on macOS (and Linux) via `socks5h://` / HTTP.
- [x] Netstack proxy tunnel (wireguard-go on `tun/netstack`, MTU 1420 / 1320 Stealth); exposes a netstack dialer. *(Task 1, commit b66f93b)*
- [x] `TunnelConfig` gains MTU (+ DNS address); netstack tunnel satisfies the tunnel seam / exposes `Net` for dialing. *(Task 1)*
- [x] SOCKS5 server (RFC 1928): no-auth, CONNECT + UDP ASSOCIATE, IPv4 + domain; IPv6 → `0x08`; BIND → `0x07`; dials via the `Dialer` interface. *(Task 2, commit 367ea67; netstack impl of Dialer lands in Task 9a)*
- [x] HTTP proxy: CONNECT tunnelling + absolute-URI forwarding (keep-alive, 1xx/Expect, hop-by-hop); dials via the `Dialer`. *(Task 3, commit 5425287)*
- [x] DNS through tunnel (resolve domain targets at `10.2.0.1` / custom DNS, via netstack); `nsDialer` implements the `Dialer` interface (IPv4-only, matching the netstack). *(Task 9a, commit 97486a2)*
- [x] Connection `mode` = tunnel | proxy; proxy branch in `doConnect` (no Router/DNS/sysctl/KillSwitch; clear leftover KS + preboot on proxy start). *(Task 9a)*
- [x] "Connected" check for proxy (§7.5): non-zero `last_handshake_time_sec` + a DNS probe through the tunnel; smart fallback WG→Stealth in the same 5s window. *(Task 9a)*
- [x] Failure behaviour (§7.6): tunnel down → SOCKS5 `0x01`, HTTP `502`; never fall back to direct; listeners stay bound while reconnecting (dialer provider returns nil during the teardown→reconnect window). *(Tasks 2/3 handlers + 9b lifecycle, commit 1a5fe84)*
- [x] Loopback-only listener server (D12 validation + §12 "address in use" message) — `internal/proxy/server.go`. *(Task 4, commit 9132931)*
- [x] Config: `[connection] mode` (default tunnel), `[proxy] socks5_listen` / `http_listen` + defaults. *(Task 5, commit 7b71ab7)*
- [x] IPC `ConnectParams.Mode`; status gains `mode`, `proxy_socks5`, `proxy_http`; `Client.Connect(server, protocol, mode)`. *(Task 6, commit 11101c2)*
- [x] CLI `pvpnctl connect --mode proxy|tunnel` + proxy status output (`socks5h://`, kill switch n/a). *(Task 7, commit bbda911)*
- [x] TUI: Settings "Connection mode" toggle; Status shows mode + proxy section (`socks5h://` hint, kill switch n/a); en/de/fr. *(Task 8, commit 32fd6ea)*
- [x] Darwin platform bits: real `hasDefaultRoute`/`WaitForDefaultRoute` via `x/net/route` *(Task 13, commit 500d0dd)*; session key from `kern.uuid` (§6.5) *(Task 12, commit 0c7762c)*; launchd plist + `install.sh`/`uninstall.sh` macOS branch + log path (§6.4) *(Task 14, commit 827a135 — live install is a real-device step, see below)*. (darwin `ForceCleanup`/sysctl already no-op from M0.)
- [x] Hermetic proxy E2E test (§14): two netstack wireguard-go devices via `conn/bindtest`; fake server TCP/UDP echo + DNS responder; drive real SOCKS5 + HTTP clients; cover connected-check and tunnel-down failures. Found & fixed a real bug: `nsDialer.DialUDP` bound to `0.0.0.0` (gVisor "no route to host" on unconnected WriteTo) → now binds the tunnel address. *(Task 11, commits 4fb5976 + f00206f)*
- [x] Docs: update README (macOS/proxy status + quickstart); `docs/architecture.md`; `docs/usage.md` (proxy setup, `socks5h://`). *(Task 15)*

## M2 — native macOS full tunnel (spec §8)
utun tunnel, routes (§8.2), scutil DNS (§8.3), IPv6 blocking, pf kill switch (§8.4), network-change/wake (§8.5), Stealth on utun, another-VPN conflict detection (§8.6), cleanup.
**Plan:** `docs/superpowers/plans/2026-12-14-m2-macos-full-tunnel.md`. **Implementation ✅ DONE** (tasks 1–13 + 15 docs; all `*_darwin.go` / additive, zero Linux behaviour change — the only shared edit is one `vpn.ReapplyKillSwitchIfPersisted()` call in daemon.go, a no-op on Linux). Phase A (1–6) host-unit-tested in CI (pf ruleset, scutil text, route builders, net-event/wake predicates, conflict detector, KS persistence); Phase B (7–13) real-device/root-gated (G2/G3). Built on the *real* `internal/vpn/tunnel.go` interfaces (`Enable(serverIP, apiIPs)` + free-func `VerifyKillSwitch`), not the spec's idealized §6.2 shapes. Final whole-branch review: **GO**.

**Deferred / open for Patrick:**
- [x] **Task 14 — flip macOS default proxy→tunnel: DONE** (`internal/config/paths_darwin.go` → `osDefaultConnectionMode = "tunnel"`), now that the tunnel is verified on hardware.
- [x] Real-device **G2** (routing/DNS) + **G3** (pf kill switch) done on-device 2026-12-14: exit IP is Proton, in-tunnel DNS, kill switch holds, clean teardown, stable 3.5-min hold. (Full §14 checklist — NetShield/port-forwarding/Secure-Core on macOS tunnel — not separately re-run.)
- [x] Open question (1) RESOLVED: pf ruleset now adds `pass out quick on utunN` via `SetTunnelInterface` once the utun exists. No leak — all traffic exits via Proton (verified).
- [ ] Minor macOS follow-ups (non-blocking, logged this run): sleep monitor occasionally logs a spurious "resumed from sleep" (handler just runs a harmless health check; 30s clock-jump threshold is sound — observe); `status` flips to Connected ~1s before routes/DNS fully settle (brief real-IP window right after connect).

**Tech-debt noted by the final review (non-blocking, fail-closed; revisit post-field-test):**
- [ ] Re-Enable KS swap is non-atomic (`Disable` then re-load leaves a sub-100ms empty-anchor window on reconnect). Faithful parity with the Linux nft path; could be tightened by dropping the pre-flush (`pfctl -f -` is itself an atomic ticket swap) — applies to Linux too.
- [ ] pf enable-reference token leak across reconnects: each reconnect's `pfctl -E` bumps pf's ref count and the prior token is never released, so pf may stay globally enabled after a full disconnect until reboot. Direction is fail-closed; benign.

## M3 — profiles + live stats (spec §9, §10)
Saved connection profiles (one-key connect; skip-invalid-with-warning; paid second pass); richer live stats (rate averaging, latency probe); `pvpnctl status --json`.
**Status: ✅ implementation complete (tasks 0–10)** on `feat/m3-profiles-and-stats`. Shipped: `[[profile]]` config + `[connection] auto_connect_profile` (lenient decode, skip-with-warning), server-resolving profile targets (`fastest` / `country:CC` / `city:CC/City` / `server:NAME`), `pvpnctl profiles` / `connect --profile NAME` / `status --json`, TUI Profiles tab (`4`) + save-as-profile (`S` on Servers), daemon-side live stats (Rx/Tx rate, latency, exit IP, proxy-active) on the Status tab. Docs in README (Profiles, Live stats, keys, CLI usage).
**Plan:** `docs/superpowers/plans/2026-12-14-m3-profiles-and-stats.md` (11 tasks). Mostly host-unit-testable (config round-trip/skip-warning, resolver with fake server lists, rate math, JSON); only the live latency probe + exit-IP match and interactive TUI need a connection/manual check. Lenient `[[profile]]` decode verified against BurntSushi/toml v1.6.0 (Primitive per profile + per-profile unknown-key scan; wrapper struct for Save round-trip). 
**Confirm-items for Patrick** (design calls resolved during the build; worth a quick confirm):
- [ ] Save-as-profile keybinding is `S` (shift-S) on the Servers tab; the Profiles tab is `4`.
- [ ] TUI profile strings use the `settings.` / `nav.` / `status.` / `servers.` i18n prefixes (the set the parity test recognises); no dedicated `profiles.` prefix, which would need the parity regex extended.
- [ ] Two transient TUI strings are intentionally NOT translated yet (plain English): the delete-confirm prompt and the in-form validation messages (`name is required`, etc.). Possible follow-up to add en/de/fr keys.
- [ ] Real-device / live-daemon manual checks still owed: TUI Profiles tab list/connect/edit/delete against a running daemon; Status tab live rates/latency/exit IP on a real connection (tunnel and proxy mode; exit IP vs a Secure Core server per G1(c)); save-as-profile round-trip (`S` -> appears in Profiles tab and `config.toml`); a deliberately malformed `[[profile]]` is skipped with a warning (daemon still starts, `pvpnctl profiles` shows it); boot auto-connect with `auto_connect_profile`.

**Known limitation / tech-debt (M3, from the final review — non-blocking):**
- [ ] A malformed `[[profile]]` is skipped-with-warning on load (by design, D12), but because `Save` re-emits only the valid `cfg.Profiles`, the broken block is **silently dropped from `config.toml` on the next connect/edit** (the daemon rewrites config on every successful connect). The warning is logged + shown in `pvpnctl profiles`/TUI, so the user is told, but they lose the chance to hand-fix the original. Consider a future "preserve unparsed `[[profile]]` blocks" pass, or at least a doc note that a warned profile must be fixed before the next connect.

## M4 — port forwarding in proxy mode (spec §11)
NAT-PMP client with injectable UDP dialer; netstack inbound TCP/UDP relay to `127.0.0.1:P`; UDP NAT table (60s idle); status updates on port change.
**Status: ✅ implementation complete** on `feat/m4-port-forwarding`. **Plan:** `docs/superpowers/plans/2026-12-14-m4-port-forwarding-proxy.md`.
- [x] NAT-PMP driven through the netstack behind a `natPMPTransport` seam: `netstackNATPMP` over `nsNATPMPDialer` (RFC-6886 client on a fresh tunnel-side UDP socket); tunnel mode keeps the host `go-nat-pmp` client unchanged. Started in `doConnectProxy`.
- [x] Inbound relay (`internal/proxy`, `Relay`): listens inside the tunnel via a `NetListener` seam (netstack) and dials the local app via a `HostDialer` seam (real loopback) — TCP per connection, UDP per peer with a 60s-idle NAT table.
- [x] Wired in `doConnectProxy`, driven by `PortForwarder.onPort → Relay.Retarget`; rebuilt per tunnel (reconnect / smart fallback) and torn down with the connection.
- [x] Status surfaced: `pvpnctl status` prints `Port fwd: <port> (<proto>)` with a `— relaying to 127.0.0.1:P` / `— nothing listening on 127.0.0.1:P` hint; the TUI shows the same.
- [x] Docs: README (Port forwarding section + feature/settings bullets), `docs/usage.md` (Port forwarding section), `docs/architecture.md` (Port forwarding (proxy mode) subsection + mode-comparison row).
- [ ] Follow-up (non-blocking, from the final whole-branch review): the relay's **same-external-port rebind after a lapse→recover** (`Retarget(0)` then `Retarget(E)` with the identical `E`) isn't exercised against the real gVisor netstack — the hermetic relay tests bind `127.0.0.1:0` through a fake `NetListener`. gVisor releases the port synchronously on `Close()`, so risk is low (worst case: `startGen` logs a bind error and the relay stays dark until the Proton-assigned port next changes — logged, not a crash). Add an E2E case if we want certainty. *(Relay status-constant string values are now pinned by `TestRelayStatusConstantsAreStableWireValues` so a rename can't silently break the CLI/TUI hint.)*

**Coverage is hermetic:** relay unit tests (TCP/UDP/lifecycle, `-race`), an RFC-6886 client test, and a full E2E over a real in-process bindtest WireGuard tunnel that drives NAT-PMP over the tunnel via a fake responder and the inbound TCP/UDP relay to a loopback app. No live Proton needed. Green on Linux + darwin, lint clean.

## Needs real-device / live verification (cannot be automated here — for Patrick)
These require a real Proton account and root on macOS; staged but unverified by the autonomous build.
- [ ] **G1** (start of M1): proxy mode, cert features, no local agent → (a) NetShield-2 domain blocked via `10.2.0.1`; (b) NAT-PMP returns a port on a real Proton P2P server; (c) Secure Core exit IP matches the listed exit IP. If (c) fails → go-vpn-lib dialer patch (§7.4). **(b) is now the only remaining real-device check for M4** and is **optional, not a blocker** — the whole NAT-PMP + relay path ships covered hermetically (see M4 above); this just confirms a live Proton grant.
- [ ] **M4 real-device end-to-end (optional, deferred to Patrick — not a blocker for merge):** with a live port-forward grant in proxy mode, confirm a real external prober can reach the forwarded port and a real BitTorrent client (e.g. qBittorrent with "allow multiple connections from the same IP address" enabled) accepts inbound peers relayed to `127.0.0.1:P`. The hermetic E2E already proves the full path with a fake responder + loopback app; this is live confirmation only.
- [x] **G2** (M2): tunnel reaches `10.2.0.1` + internet through Proton, scutil makes the tunnel resolver default — verified on-device 2026-12-14.
- [x] **G3** (M2): `com.apple/250.pvpn` anchor + `pass out on utun` + `block drop out quick all` behave correctly; traffic exits via Proton, no leak — verified on-device 2026-12-14.
- [ ] Manual checklist (§14): connect/disconnect both modes; DNS + IPv6 leak checks; kill switch (Wi-Fi off; `pvpnd` killed); sleep/wake; Wi-Fi network switch; Stealth + smart fallback; reboot with auto-connect + KS marker. (Free-account check optional.)
- [ ] **macOS install dry-run** (Tasks 14 + macOS fixes, not runnable in the autonomous build): `sudo ./install.sh` on macOS loads the `com.pvpn.pvpnd` LaunchDaemon and `pvpnd` starts (check `/Library/Logs/pvpn/pvpnd.log`); confirm the daemon starts cleanly now that it uses the built-in `admin` group (no `pvpn` group needed) and no longer crash-loops; the daemon creates `/var/run/pvpn/` and an admin user's CLI/TUI can reach the socket (`root:admin 0660` — socket/Local-Network behaviour = part of G2); a fresh config defaults to **proxy** mode so the first connect works without `--mode`; `sudo ./uninstall.sh` cleanly bootouts + removes. The release workflow now publishes `*-darwin-*` assets, so the one-liner works once a release is cut from these commits; a `make install`-from-source macOS path is still not added (see idea below).

## Known issues / tech debt
- [ ] Pre-existing data race: daemon signal handler reads `d.netMon`/`d.sleepMon` while `Run()` assigns them (predates M0; not exercised by current tests). Candidate for a hardening pass — guard with a mutex or set before installing the handler.
- [ ] gVisor netstack `stack.Close()` is NOT called by wireguard-go's `netTun.Close()` at the pinned version (`v0.0.0-20231211153847`), so netstack stack resources may linger across many proxy-mode reconnects. Watch memory/fd growth during long reconnect loops; may need an upstream bump or an explicit stack teardown. *(Noted during M1 Task 1 review.)* **Recommended before relying on proxy mode for very-long-lived sessions: a reconnect/fallback soak test** — the E2E covers a single connect + tunnel-down, not a reconnect/smart-fallback loop (each builds a fresh netstack tunnel after closing the prior one). *(Reaffirmed by the M1 final review.)*
- [x] ~~`Connection.lastMode` dead field~~ removed; ~~`config.ProxyConfig.Validate()` unused~~ now wired as an early guard in the daemon proxy-connect path. *(commit 9603fcd)*
- [ ] Remaining final-review nit (stylistic, non-blocking): `daemon.cmdStatus` mixes `d.conn` field access with the local `conn` snapshot for `ProxyAddrs()` (same object in practice).
- [ ] macOS socket access relies on the user being in the `admin` group (gid 80) at the OS/Directory-Services level (the daemon sets the socket `root:admin 0660`). Confirm on a real Mac that an admin user's TUI/CLI reaches the socket; add a one-line doc note if the current docs don't make the admin-membership requirement explicit. *(M1 final review.)*
- [x] ~~macOS teardown DEADLOCK~~ FIXED (branch `fix/teardown-deadlock-recovery`, commit 4f268bf). `teardown()` closes the Local Agent before disabling the kill switch; `go-vpn-lib`'s `AgentConnection.Close()` TLS-closes to 10.2.0.1 over the tunnel with no deadline, so over a wedged tunnel it blocked forever — `ks.Disable()` never ran and Ctrl-C / `disconnect` left the host network stranded behind the kill switch until a reboot (the on-disk marker persisted, re-blocking on the next start). `LocalAgent.Close()` is now bounded by a 2s `closeWithTimeout`. Shipped `pvpn-recover-macos.sh` as a belt-and-suspenders recovery tool. *(Found on-device 2026-12-14: the daemon log hung at "LocalAgent: closing" after Ctrl-C and the net never came back.)*
- [x] ~~macOS shutdown strands the network~~ FIXED (branch `fix/stop-monitor-hang`, commits a8a9863 + **d41a50b**; PR #8). Took three layers to reach the real cause, pinned on-device with step-by-step shutdown tracing: (1) PR #7 bounded `la.Close` — necessary, not sufficient; (2) a8a9863 bounded the monitor stops via `runBounded` — got `Stop()` past the monitor `wg.Wait` hang, still not sufficient; (3) **d41a50b is the real fix.** Root cause: `d.cancel()` prompts go-vpn-lib's Local Agent to close its TLS connection through **cgo**, and over a wedged tunnel (after a sleep/wake thrash) that close **crashes the whole process**. A crash in any goroutine kills the program, so no amount of bounding/goroutine-isolation around the teardown helps — it only relocates the crash. As long as cancel/teardown ran before the kill-switch flush, Ctrl-C exited with pf still blocking + marker present + routes/DNS left → net stranded until reboot. Fix: **reorder `Stop()` to restore the network FIRST** (`ForceCleanup` + `ShutdownKillSwitch`: flush pf, clear marker, remove routes, revert DNS), THEN `d.cancel()`, stop monitors, and run the graceful teardown as a bounded + panic-guarded best effort. Verified on-device: Ctrl-C after a thrash logs `shutdown: host network restored` and `ping 1.1.1.1` = 0% loss, no recovery script. Diagnosis was blocked for several rounds because the `--log-file` output is lost on abnormal exit (synchronous writes, but the process is killed mid-write) — the terminal (stderr) is the only reliable shutdown record.
- [ ] go-vpn-lib `AgentConnection.Close()` crashes the process (cgo) when closing over a dead/wedged tunnel. This is the underlying defect behind the shutdown saga above — the daemon now restores the network *before* triggering it, so it's harmless, but the process still dies ungracefully (never reaches `os.Exit(0)`) on a wedged Ctrl-C. Options: skip the graceful teardown entirely on shutdown (clean exit, lose the graceful Local-Agent close), or raise it upstream (YourDoritos/pVPN vendors go-vpn-lib). Low priority — cosmetic now.
- [ ] macOS network/sleep monitors THRASH. On-device the daemon logged "System resumed from sleep, checking connection..." every 1–2s for minutes (faster than the 5s sleep ticker → it's the NET monitor's `onNetworkChange` firing on repeated interface/address events, not only the sleep monitor; `shouldTriggerRouteEvent` does not pid-filter `RTM_IFINFO`/`RTM_NEWADDR`). Each runs a health check + `RefreshLANSnapshot` — harmless individually, but the volume fed reconnect churn AND is what wedged `Stop()` (now survived via the bounded shutdown above, but the thrash itself should be fixed). Investigate `internal/daemon/netevents_darwin.go` (interface/addr event filtering + debounce) and the clock-jump detector. Separately, each such line is logged twice (OnLog mirror + broadcast) — dedupe.

## Richer TUI (btop/abtop-inspired) — post-M4, net-new scope
Not part of the original M0–M4 roadmap; came out of a UX discussion. The TUI is on
Bubble Tea + Lip Gloss + `bubbles` (only `textinput` used today), and the daemon already
streams rx/tx rate, latency and exit IP (M3 live stats) + a 2s status tick — so this is
almost entirely a presentation change, not new plumbing.
- **Tier 1 — ✅ MERGED to `main` (PR #10, merge commit aa6baac; manual verification +
  screenshot refresh still owed):** a live up/down throughput graph on
  the Status view, a latency sparkline, and a persistent footer hotkey bar (the footer also
  delivers the earlier quit-hint / no-daemon UX polish, so that is folded in here rather than
  shipped separately). Enrich the Status tab in place; keep the centered card for
  connecting / reconnecting / error. ~medium lift. Shipped: header strip (badge · server+flag ·
  entry→exit route · duration), dual-series braille throughput graph (↓/↑) with rate labels +
  compact y-axis ("Waiting for traffic…" until samples arrive; daemon + standalone), daemon-only
  latency sparkline, side-by-side Connection/Live panels, state-aware footer hotkey bar on every
  tab, compact-card fallback on small terminals. Charting via `NimbleMarkets/ntcharts`, isolated
  to `internal/tui/chart.go`. en/de/fr strings added for the new panel/footer keys.
- **Tier 2 — POTENTIAL (documented, not scheduled):** denser Status panel grid with gradient
  meters (server-load bar, NetShield indicator, latency→quality gauge) and a richer, sortable
  Servers table via `bubbles/table` (colored load bars, feature badges, sort by load/latency).
  The Servers-table refactor is the biggest chunk — `internal/tui/servers.go` is ~992 lines
  and load-bearing (filters, search, save-as-profile `S`, VPN-state coloring), so swapping the
  renderer must preserve all of it. ~large lift; needs its own brainstorm/spec when picked up.
- **Deferred by choice:** Tier 3 (full btop-style multi-panel dashboard with reflow/presets) —
  diminishing returns for a VPN, whose data is mostly static once connected.
- Cross-cutting for either tier: en/de/fr i18n parity for any new strings (there is a German-
  complete parity test); a braille/terminal fallback; and any chart dependency goes through
  `go mod tidy` / govulncheck / lint on both GOOS.

**Tier 1 follow-ups (pre-existing issues surfaced during the Tier 1 build — non-blocking):**
- [ ] **Overlapping tick loops in `internal/tui/app.go`.** Multiple independent `TickCmd`
  emitters (Connect / Connected / the `1`-press) plus a shared spinner/stats `tickMsg` type
  cause several concurrent poll/render loops after a connect. Pre-existing; now benign for the
  throughput graph because Tier 1's sampling is throttled (`dueForSample` in `status.go`), but it
  still wastes daemon polls and renders. Fix idea: a single-loop guard (a `ticking bool`) or a
  dedicated stats-poll message type distinct from the spinner tick.
- [ ] **Compact Status card can overflow at very short terminal heights.** `internal/tui/status.go`'s
  `viewConnectedCompact` renders ~22 rows for a rich daemon connection; `lipgloss.Place` centers
  but does not clip, so at model heights ~12–20 it can spill below the footer. Pre-existing
  (unchanged by this feature). Fix idea: clip/trim the compact card to the height budget.
- [ ] **Status screenshot needs regenerating on a real terminal with a live connection.** The
  `assets/tui-status.png` (and the `tui-grid.png` montage) predate the dashboard and were left
  untouched this pass. `tools/screenshot` renders the TUI models through their **exported** entry
  points only, but the graph's rate-history ring (`rateHistory.push`), the `fromDaemon`+latency
  state behind the sparkline, and the footer (`renderFooter`, composed only in `App.View`) are all
  unexported and only populated by live `Update` ticks — so a headless regen produces an **empty**
  dashboard (graph reads "Waiting for traffic…", no sparkline, no footer). Regenerating headlessly
  would commit a misleading image, so it was deferred rather than faked. Recapture on a real
  terminal with a live daemon-mode connection (populated graph + latency sparkline + footer), then
  rerun `tools/screenshot/compose.sh` to rebuild the PNGs/grid. (Fixing this properly would mean
  adding exported screenshot hooks to `internal/tui` — out of scope for a docs-only task.)

## Whole-branch code-review + CI hardening (PR #11 → `main`, 2026-12-24)
A `/code-review` over the whole fork diff (run from a `dev` branch cut off `main`) surfaced 1 important + 5 nits; all fixed and verified by a second review pass, then merged as commit `0eb6bc7`.
- [x] **`broadcastStats` goroutine bound to its connection** (important): the stats loop took no connection argument and only returned when `d.conn == nil`, so after a manual reconnect the superseded goroutine kept feeding `d.rates` against the *new* connection — corrupting live rates (the richer-TUI headline feature) and leaking a goroutine. Now takes `conn *vpn.Connection` and exits when `d.conn != conn`, mirroring `probeLatencyLoop`. *(internal/daemon/daemon.go)*
- [x] **Daemon `--log-file` is owner-only** now (`0o600`, and no more unconditional `Chmod`-widen): the log holds server IPs / connect events and was being created/left world-readable `0644`. *(cmd/pvpnd/main.go)*
- [x] **HTTP upgrade (WebSocket) path fixed end-to-end**: `stripHopByHop` was removing the request's `Connection`/`Upgrade` headers, so a legitimate `101` could never occur; now those headers are preserved for upgrade requests, the `101` response head is forwarded verbatim, and both directions are spliced honoring already-buffered bytes. Gated behind the upgrade/101 checks so the common path is untouched. *(internal/proxy/http.go)*
- [x] **UDP relay flow cleanup on write error**: on a `g.udp.WriteTo` failure the NAT entry is now deleted and the per-flow host conn closed before returning (was a flow + goroutine leak). *(internal/proxy/relay.go)*
- [x] **Standalone proxy mode refused up front** with a clear, translated message (`status.proxy_needs_daemon`, en/de/fr) instead of silently misbehaving — standalone is the daemon-less path and can't run the proxy listeners; tunnel mode is unaffected. *(internal/tui/app.go)*
- [x] **Recover-script hygiene**: debug log relocated to `${TMPDIR:-/tmp}/pvpn-recover-debug.log` (no hardcoded username committed to the repo) and tightened to `chmod 0600` (consistent with the daemon-log fix, since `/tmp` can be shared). *(pvpn-recover-macos.sh)*
- New regression tests: `TestHTTPUpgradeRelaysBidirectionally` (proxy), `TestRelay_UDP_TunnelWriteError_DropsFlow` (proxy), `TestStandaloneProxyRefused` (tui).

**CI change (bundled into PR #11):**
- [x] The Linux `build` job now **also cross-compiles the macOS code** — `GOOS=darwin go build + vet + test-compile` — so every run gets a darwin build/vet signal even when no hosted macOS runner is free. *(Kept from a background Claude session's commit 94f4db2.)*
- [x] **Removed** that same commit's `continue-on-error: true` on `build-macos`. It did not achieve its goal: the macOS runner shortage shows up as a job *cancellation* ("not acquired by Runner of type hosted"), which `continue-on-error` does **not** suppress (the run went red anyway), and it would have *masked a genuine macOS test failure* when a runner was available. *(commit df6340e — see the merge-gate note under Conventions.)*

## Ideas / later (spec §16 — out of current scope)
- Per-app isolation on Linux (network namespaces, `pvpnctl exec`).
- ProxyBridge integration on macOS (profiles that write ProxyBridge rules → per-app routing for GUI apps).
- Running a full tunnel and a proxy simultaneously.
- Closing the macOS boot-time kill-switch gap.
- Live feature changes (NetShield etc.) on an active connection without reconnect.

## Conventions
- One feature branch + PR per milestone, into `pmcb87/pVPN` `main`. Merge when reviews pass and CI is green — with one standing exception. The `build-macos` job is chronically **capacity-cancelled** by GitHub (the hosted macOS runner is never acquired: 0 steps, ~15m), which is NOT a code failure. When Linux `build` is green (it now also cross-compiles the darwin code) **and** the darwin suite passes locally on Patrick's Mac, a `build-macos` *cancellation* is treated as mergeable (precedent: PR #9, PR #11). A genuine `build-macos` *failure* (steps actually ran and failed) still blocks.
- Every change keeps Linux behaviour identical unless explicitly intended; darwin stubs carry `// M1:`/`// M2:` successor notes.
- Do NOT contact upstream `YourDoritos/pVPN` (per Patrick's decision 2026-12-14).
