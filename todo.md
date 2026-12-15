# pVPN fork — TODO & ideas

Living tracker for the macOS + proxy-mode + profiles work on `pmcb87/pVPN`.
Design spec: `docs/superpowers/specs/2026-12-13-pvpn-macos-and-proxy-mode-design.md`.
Last updated: 2026-12-14 (M3 implementation complete).

## Status at a glance
- **M0 — platform layer: ✅ DONE & merged** (PR #1). Whole module builds on macOS; zero Linux behaviour change; `build-macos` CI job green. No darwin runtime VPN behaviour yet (stubs).
- **M1 — proxy mode: ✅ implementation complete** (branch `feat/m1-proxy-mode`, not yet merged). All 16 plan tasks done + 4 macOS-completeness fixes (admin group, proxy default on macOS, `/etc/pvpn` purge, darwin release assets). Green on Linux + darwin (`-race`), lint clean, hermetic proxy E2E passing. Pending: final review → PR → merge. Real-device checks (G1/G2 + install dry-run) deferred to Patrick.
- **M2 — native macOS full tunnel: ✅ COMPLETE, VERIFIED ON HARDWARE & MERGED** (PR #5 → `main`; originally PR #3, recreated after the stacked base branch was deleted during the M1 merge). All implementation tasks done incl. Task 14 (macOS default flipped proxy→tunnel) and Task 15 docs. utun tunnel, PF_ROUTE routes + IPv6 reject, scutil DNS, pf kill switch, net-change/wake monitors, conflict guard, ForceCleanup, boot re-apply. Green on darwin (`-race`, both arches) + Linux container (`-race`); golangci-lint v2.12.2 clean on **both** Linux and darwin GOOS. **On-device verification 2026-12-14 (Apple silicon, live Proton VPN Plus):** connects, exit IP is Proton (verified LA server), in-tunnel DNS, pf kill switch holds, clean disconnect restores the net, stable 3.5-min hold with zero reconnect churn. Fixing three real-device bugs the local/CI suites missed got it there (each zero-Linux-change): (1) kill switch had no `pass out on utun` → `SetTunnelInterface` + always-clear-on-shutdown (b5f2fce); (2) IPv6 reject routes need a gateway or macOS returns EINVAL (b497f4d); (3) **the loop bug** — `RefreshLAN` followed the tunnel's own default and pinned the server route through the tunnel; `parseDefaultGateway` now skips `utunN` (94d6621). Plus `pvpnd --log-file` + daemon now mirrors OnLog to the log. **macOS now defaults to full tunnel.**
- **M3 — profiles + live stats: ✅ implementation complete** (branch `feat/m3-profiles-and-stats`, PR #6 → `main`). All plan tasks 0–10 done. Green on darwin (both arches) + Linux container, `-race`, golangci-lint v2.12.2 clean on both GOOS, gofmt clean, `go mod tidy` no-op. Pending: the real-device live-daemon checks below.
- **M4 — port forwarding in proxy mode: ⬜ not started.**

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

## Needs real-device / live verification (cannot be automated here — for Patrick)
These require a real Proton account and root on macOS; staged but unverified by the autonomous build.
- [ ] **G1** (start of M1): proxy mode, cert features, no local agent → (a) NetShield-2 domain blocked via `10.2.0.1`; (b) NAT-PMP returns a port on a P2P server; (c) Secure Core exit IP matches the listed exit IP. If (c) fails → go-vpn-lib dialer patch (§7.4).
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
- [ ] macOS sleep monitor THRASHES. On-device the daemon logged "System resumed from sleep, checking connection..." every few seconds for minutes straight (far beyond the "occasional spurious wake" assumed in the M2 follow-up above). Each fires a harmless health check, but the volume is wrong and fed reconnect churn. Investigate the wake/clock-jump detector in `internal/daemon/netevents_darwin.go` (looks like it re-arms or re-detects in a tight loop). Separately, each such line is logged twice (OnLog mirror + broadcast) — dedupe the daemon log.

## Ideas / later (spec §16 — out of current scope)
- Per-app isolation on Linux (network namespaces, `pvpnctl exec`).
- ProxyBridge integration on macOS (profiles that write ProxyBridge rules → per-app routing for GUI apps).
- Running a full tunnel and a proxy simultaneously.
- Closing the macOS boot-time kill-switch gap.
- Live feature changes (NetShield etc.) on an active connection without reconnect.

## Conventions
- One feature branch + PR per milestone, into `pmcb87/pVPN` `main`. Merge when CI is green on both runners and reviews pass.
- Every change keeps Linux behaviour identical unless explicitly intended; darwin stubs carry `// M1:`/`// M2:` successor notes.
- Do NOT contact upstream `YourDoritos/pVPN` (per Patrick's decision 2026-12-14).
