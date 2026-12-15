# M3: Profiles + Live Stats — Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers-extended-cc:subagent-driven-development (if subagents available) or superpowers-extended-cc:executing-plans to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add saved connection **profiles** (named target + feature overrides, resolved to a server at connect time) and **live stats** (transfer rates, latency, exit IP, proxied-connection count), exposed through config, IPC, CLI and TUI, with zero regression to existing tunnel/proxy behaviour.

**Architecture:** Profiles are a new `[[profile]]` array-of-tables plus `[connection] auto_connect_profile`, decoded *leniently* so one malformed profile is skipped-with-warning instead of failing startup (D12). A pure `internal/profile` resolver turns a `ProfileConfig` into an `*api.LogicalServer` by reusing the existing `api.ServerFilter` / `FindFastestServer` / `FindServerByName` selection code (plus a case-insensitive city match and a second tier-ignoring pass that distinguishes "needs a paid plan" from "no match"). The daemon resolves a requested profile name after `cfg.Reload()`, applies the profile's per-connect feature overrides on top of the globals, and connects. Live stats are computed daemon-side: rates are the delta of successive `Stats()` samples averaged over 3 samples, latency is the RTT of a DNS probe to the tunnel DNS (host stack in tunnel mode, netstack in proxy mode), exit IP comes from the connected server's listed exit IP (no external lookup), and the proxied-connection count is an atomic counter in `internal/proxy`. All new config sections/fields and IPC fields are additive and backward-compatible.

**Tech Stack:** Go 1.26; BurntSushi/toml v1.6.0 (`Primitive` + `MetaData.PrimitiveDecode`/`Undecoded` for lenient decode); existing `internal/api` server selection; `golang.zx2c4.com/wireguard` netstack (latency probe in proxy mode); Bubble Tea TUI; `internal/i18n` (en/de/fr parity).

**Reference:** The design spec `docs/superpowers/specs/2026-12-13-pvpn-macos-and-proxy-mode-design.md` is authoritative. M3 covers §9 (Profiles, ~455–513), §10 (Live stats, ~515–529), §6.3 (modes/entry points), §12 (error cases), §13 (gates) and §14 (testing). Each implementer is given its task text in full; the spec is in the repo for detail.

**Invariants (every task):**
- **Zero regression.** New config sections/fields and IPC fields are additive. `config.Save` round-trips `[[profile]]` and `[proxy]` unchanged. Omitted JSON fields default cleanly for older clients. The non-profile connect path produces byte-identical effective connect parameters to today (verified by the existing suite + a new builder unit test). Each task states how existing flows are untouched.
- **Lenient profile decode (D12).** The main `toml.Decode` into `*Config` must NOT see `[[profile]]` as a typed slice (one bad field would fail the whole file). Profiles are captured as `[]toml.Primitive` in a one-field decode shim, each validated individually; a malformed profile is skipped and recorded as a warning (profile name + key), never a startup failure.
- **Dual-OS gate.** `go build ./...`, `go vet ./...`, `go test ./...` and `go test -race ./...` green on darwin; `GOOS=linux go build ./...` clean; `gofmt -l` empty; `golangci-lint run` (v2.12.2) clean; `go mod tidy` leaves go.mod/go.sum unchanged. The Linux CI job and the macOS CI job both run build/vet/test/-race.
- **i18n parity.** Any new TUI string adds a key to `en.toml`, `de.toml` and `fr.toml` with a prefix the parity test recognises (`nav|app|login|status|servers|settings`). `go test ./internal/i18n/` must stay green (used-keys-exist, no-unused-keys, no-unknown-keys, German-complete, placeholders, fit).
- **Frequent commits.** One conventional-commit per task (e.g. `feat(m3): ...`, `test(m3): ...`).

---

## File structure

**New:**
- `internal/profile/resolve.go` — pure profile resolver: target parsing, `ServerFilter` build, city match, `server:NAME` online/tier checks, two-pass paid-plan detection. Imports only `internal/api` + `internal/config`.
- `internal/profile/resolve_test.go` — resolver unit tests against a fixture server list (free/paid/offline/city variants).
- `internal/daemon/stats.go` — `rateTracker` (3-sample rate averaging) + `measureLatency` timing core. Pure.
- `internal/daemon/stats_test.go` — rate-averaging + latency-timing unit tests.
- `internal/config/profiles_test.go` — lenient decode, skip-with-warning, round-trip Save, uniqueness/validation tests.
- `internal/profile/doc.go` *(optional)* — package doc.

**Modified:**
- `internal/config/config.go` — `ConnectionConfig.AutoConnectProfile`; `ProfileConfig` + `ProfileWarning` types; `Config.Profiles`/`ProfileWarnings` (both `toml:"-"`); `allowedProfileKeys`; `loadProfiles`; `Load` captures `MetaData`; `Save` emits `[[profile]]` via an encode wrapper; validation helpers.
- `internal/ipc/protocol.go` — `ConnectParams.Profile`; `StatusData` gains `RxRate`,`TxRate`,`LatencyMS`,`ExitIP`,`ProxyActive`; `StatsUpdateData` gains `RxRate`,`TxRate`,`LatencyMS`.
- `internal/ipc/client.go` — `Connect` gains a `profile` argument.
- `internal/proxy/server.go` + `internal/proxy/server_test.go` — atomic active-connection counter + `ActiveConns()`.
- `internal/vpn/connection.go` + a test — `ConnectionInfo.ExitIP` (set in both connect paths); `ProxyActiveConns()`; `LatencyNet()` accessor (netstack handle for the proxy-mode probe, nil in tunnel mode).
- `internal/daemon/daemon.go` — profile resolution + effective-override builder in `cmdConnect`/`doAutoConnect`; stats sources (rates/latency/exit_ip/proxy_active) in `cmdStatus` and `broadcastStats`; latency ticker; `auto_connect_profile`; profile-warning logging.
- `cmd/pvpnctl/main.go` + `cmd/pvpnctl/main_test.go` — `pvpnctl profiles`; `connect --profile NAME`; `status --json`; `connectOpts.profile`.
- `internal/tui/app.go` — `ViewProfiles`, tab `4`, nav render, routing.
- `internal/tui/profiles.go` *(new)* + `internal/tui/profiles_test.go` *(new)* — Profiles tab model (list/connect/edit/delete), pure helpers unit-tested.
- `internal/tui/servers.go` + a test — "save as profile" action.
- `internal/tui/status.go` + a test — show rates/latency/exit IP.
- `internal/i18n/locales/{en,de,fr}.toml` — new strings.
- `README.md` — key table (Profiles tab + save-as-profile), profiles + live-stats docs, `status --json`.
- `todo.md` — M3 progress.

**No change to:** `internal/config/paths*.go`, `internal/api/*` (resolver only *reads* exported functions), `internal/vpn/tunnel*.go` route/DNS/killswitch logic, Linux-specific files.

---

## Task 0: Config — `[[profile]]` schema, lenient decode/encode, `auto_connect_profile`

Spec §9.1. **Host-unit-testable.**

**Files:**
- Modify: `internal/config/config.go`
- Create: `internal/config/profiles_test.go`

**Context (verified against BurntSushi/toml v1.6.0):**
- The main `toml.Decode(data, cfg)` with `Config.Profiles` tagged `toml:"-"` **ignores** `[[profile]]` entirely and does *not* error even when a profile field has a type mismatch (confirmed). Undecoded profile keys simply appear in `md.Undecoded()`.
- A second decode into a one-field shim `struct{ Profile []toml.Primitive `toml:"profile"` }` captures each `[[profile]]` as a `toml.Primitive`; the top-level decode never fails on an in-profile type error (deferred).
- `md.PrimitiveDecode(prim, &pc)` into a typed struct returns a clear error naming the key on a type mismatch (e.g. `toml: line N (last key "profile.netshield"): incompatible types: TOML value has type string; destination has type integer`).
- `md.PrimitiveDecode(prim, &map[string]any{})` enumerates the keys present in that one profile (original case preserved), so unknown-key detection is per-profile — needed because `md.Undecoded()` is global and cannot tell array elements apart.
- Encoding `[]ProfileConfig` through a wrapper struct that embeds `Config` and adds an explicit `Profiles []ProfileConfig `toml:"profile,omitempty"`` field emits `[[profile]]` blocks (the outer field shadows the embedded `toml:"-"` one). Confirmed round-trips valid profiles and the `[proxy]` section unchanged.
- Inheritance ("omitted = inherit global") uses pointer/empty-typed fields with `omitempty`: `*int`/`*bool` left nil, `string` left "", `[]string` left nil are not written and signal "inherit".

**Steps:**

- [ ] **Step 1 — types.** Add to `config.go`:
  ```go
  // ProfileConfig is one saved connection profile ([[profile]], §9.1).
  // Omitted inheriting fields keep their zero value (nil / "") and mean
  // "inherit the global setting at connect time".
  type ProfileConfig struct {
      Name           string   `toml:"name"`
      Target         string   `toml:"target"`             // "fastest" | "country:CC" | "city:CC/City" | "server:NAME"
      Filters        []string `toml:"filters,omitempty"`  // any of "p2p","secure_core","tor","streaming"
      Mode           string   `toml:"mode,omitempty"`     // "tunnel"|"proxy"; "" = [connection] mode
      Protocol       string   `toml:"protocol,omitempty"` // "smart"|"wireguard"|"stealth"; "" = global
      Netshield      *int     `toml:"netshield,omitempty"`
      PortForwarding *bool    `toml:"port_forwarding,omitempty"`
      Killswitch     *bool    `toml:"killswitch,omitempty"` // tunnel mode only; ignored in proxy mode
  }

  // ProfileWarning records a profile that was skipped (D12). Never persisted.
  type ProfileWarning struct {
      Profile string // the [[profile]] name, or "#N" when the name is missing/unreadable
      Key     string // the offending key, or "" when the whole profile is at fault
      Reason  string // short human-readable reason
  }
  ```
  Add `AutoConnectProfile string `toml:"auto_connect_profile,omitempty"`` to `ConnectionConfig` (after `AutoConnect`). Add to `Config`:
  ```go
  // Profiles are parsed from [[profile]] blocks by loadProfiles, not by the
  // main toml.Decode (that path is brittle, D12). Emitted on Save.
  Profiles        []ProfileConfig  `toml:"-"`
  ProfileWarnings []ProfileWarning `toml:"-"` // diagnostics; never written to disk
  ```
  Add the allowed-key set + enum sets (lowercase; comparisons case-insensitive):
  ```go
  var allowedProfileKeys = map[string]bool{
      "name": true, "target": true, "filters": true, "mode": true,
      "protocol": true, "netshield": true, "port_forwarding": true, "killswitch": true,
  }
  var validProfileFilters = map[string]bool{"p2p": true, "secure_core": true, "tor": true, "streaming": true}
  ```
  `DefaultConfig` does not change (no default profiles; `AutoConnectProfile` defaults to "").

- [ ] **Step 2 — write the failing test first.** Create `profiles_test.go` with (use `setTestPaths`/`EnsureDirs` helpers already in the package):
  - `TestLoadProfiles_Valid`: a config with two valid `[[profile]]` (one `country:US` + `filters=["p2p"]` + `netshield=2`, one `server:CH#1` with `killswitch=false`) loads into `cfg.Profiles` with the right field values; `Netshield` pointer is non-nil and `*Netshield==2`; an omitted `Mode` is "".
  - `TestLoadProfiles_SkipMalformedTypeMismatch`: a profile with `netshield = "two"` is skipped; `cfg.Profiles` excludes it; `cfg.ProfileWarnings` has one entry naming that profile and `Key` containing `netshield`. The *other* valid profiles still load. `Load` returns no error.
  - `TestLoadProfiles_SkipUnknownKey`: a profile with `bogus = true` is skipped with a warning naming `bogus`.
  - `TestLoadProfiles_SkipMissingName` and `TestLoadProfiles_SkipDuplicateNameCaseInsensitive`: `name=""` skipped; `"US"` and `"us"` → second skipped as duplicate.
  - `TestLoadProfiles_SkipBadTargetAndFilter`: `target = "planet:mars"` skipped (`Key`=target); `filters = ["banana"]` skipped (`Key`=filters).
  - `TestSave_RoundTripsProfilesAndProxy`: build a `Config` with one profile (some fields set, some omitted) + a non-default `[proxy]` + `auto_connect_profile`, `Save`, `Load`, assert the profile, `[proxy]` and `auto_connect_profile` survive unchanged and no spurious keys appear (omitted pointer fields stay omitted). A second Save/Load is idempotent.
  - `TestLoad_NoProfilesIsClean`: a config with no `[[profile]]` loads with `len(cfg.Profiles)==0` and `len(cfg.ProfileWarnings)==0` (regression: existing configs unaffected).

- [ ] **Step 3 — run (expect FAIL).** `go test ./internal/config/ -run Profiles -run RoundTrip` → compile error / failures (types/functions missing). Expected.

- [ ] **Step 4 — implement.** In `config.go`:
  - Change `Load` to keep the metadata and call `loadProfiles`:
    ```go
    if _, err := toml.Decode(string(data), cfg); err != nil {
        return nil, fmt.Errorf("parse config: %w", err)
    }
    cfg.loadProfiles(string(data))
    return cfg, nil
    ```
    (The main decode ignores `[[profile]]` because `Config.Profiles` is `toml:"-"`; a type error inside a profile does NOT fail here — verified. Genuine whole-file syntax errors still fail with "parse config", keeping `TestLoadMalformedTOML` green.)
  - Add `loadProfiles`:
    ```go
    func (c *Config) loadProfiles(data string) {
        var shim struct {
            Profile []toml.Primitive `toml:"profile"`
        }
        md, err := toml.Decode(data, &shim)
        if err != nil {
            return // profile array itself unparseable; main decode already succeeded on the rest
        }
        seen := make(map[string]bool)
        for i, prim := range shim.Profile {
            label := fmt.Sprintf("#%d", i+1)

            // Enumerate present keys (case-insensitive) for name + unknown-key detection.
            var raw map[string]any
            if err := md.PrimitiveDecode(prim, &raw); err != nil {
                c.warnProfile(label, "", "unreadable profile")
                continue
            }
            lc := make(map[string]any, len(raw))
            for k, v := range raw {
                lc[strings.ToLower(k)] = v
            }
            if n, ok := lc["name"].(string); ok && n != "" {
                label = n
            }
            unknown := ""
            for k := range lc {
                if !allowedProfileKeys[k] {
                    unknown = k
                    break
                }
            }
            if unknown != "" {
                c.warnProfile(label, unknown, "unknown key")
                continue
            }

            // Typed decode: validates value types (e.g. netshield must be int).
            var pc ProfileConfig
            if err := md.PrimitiveDecode(prim, &pc); err != nil {
                c.warnProfile(label, keyFromDecodeErr(err), "invalid value")
                continue
            }
            if pc.Name == "" {
                c.warnProfile(label, "name", "missing name")
                continue
            }
            if seen[strings.ToLower(pc.Name)] {
                c.warnProfile(pc.Name, "name", "duplicate name")
                continue
            }
            if key, reason := validateProfile(&pc); key != "" || reason != "" {
                c.warnProfile(pc.Name, key, reason)
                continue
            }
            seen[strings.ToLower(pc.Name)] = true
            c.Profiles = append(c.Profiles, pc)
        }
    }

    func (c *Config) warnProfile(profile, key, reason string) {
        c.ProfileWarnings = append(c.ProfileWarnings, ProfileWarning{Profile: profile, Key: key, Reason: reason})
    }
    ```
  - `validateProfile` (returns the offending key + reason, or "","" when valid): `Target` must match one of `fastest`, `country:XX` (2 letters), `city:XX/<non-empty>`, `server:<non-empty>` — else key `target`. Each `Filters` entry must be in `validProfileFilters` — else key `filters`. `Mode` if set ∈ {tunnel,proxy} — else key `mode`. `Protocol` if set ∈ {smart,wireguard,stealth} — else key `protocol`. `Netshield` if set ∈ 0..2 — else key `netshield`. (Keep it small; the resolver re-parses `Target` for selection.)
  - `keyFromDecodeErr(err)`: best-effort extraction of the key from the BurntSushi error string (it contains `last key "profile.<key>"`); fall back to "" if not found. Small helper; unit-tested indirectly by `TestLoadProfiles_SkipMalformedTypeMismatch`.
  - Change `Save` to emit profiles without duplicating section fields:
    ```go
    wrapper := struct {
        *Config
        Profiles []ProfileConfig `toml:"profile,omitempty"`
    }{Config: c, Profiles: c.Profiles}
    if err := encoder.Encode(wrapper); err != nil {
        return err
    }
    ```
    (The embedded `*Config.Profiles` is `toml:"-"`; the outer explicit `Profiles` shadows it and is emitted — verified. `ProfileWarnings` is `toml:"-"` so never written.)
  - Ensure `strings` is imported (it is already used elsewhere? add if missing).

- [ ] **Step 5 — run (expect PASS).** `go test ./internal/config/` → all green (new + existing: `TestLoadMalformedTOML`, `TestPartialTOMLLoad`, proxy round-trip unaffected).

- [ ] **Step 6 — gate + commit.** `gofmt -l internal/config`, `go vet ./internal/config/`, `golangci-lint run ./internal/config/...`. Commit: `feat(m3): lenient [[profile]] config decode/encode + auto_connect_profile`.

**Review:** substantive (the D12-lenient decode is the crux).

---

## Task 1: Profile resolver (`internal/profile`)

Spec §9.2, §12 ("Profile unresolvable"). **Host-unit-testable.**

**Files:**
- Create: `internal/profile/resolve.go`
- Create: `internal/profile/resolve_test.go`

**Context:** The resolver builds on the existing `api` selection code (do not reinvent it): `api.FilterServers`/`api.FindFastestServer(servers, api.ServerFilter{...}, userTier)` (sorted by score then load, and it already excludes servers with `EffectiveTier() > userTier`), `api.FindServerByName`, `LogicalServer.IsOnline()`, `.EffectiveTier()`, `.City`, feature constants `api.ServerFeature{P2P,SecureCore,Tor,Streaming}`, and tier constants. `ServerFilter` has no city field and `SearchQuery` is fuzzy, so `city:` is handled by filtering on country then a case-insensitive **exact** `City` match.

**Steps:**

- [ ] **Step 1 — write the failing test first.** `resolve_test.go` with a fixture `[]api.LogicalServer` containing: `US#1` (tier Plus, online, P2P, City "New York"), `US#2` (tier Free, online, City "New York"), `US#3` (tier Plus, offline), `DE#1` (tier Plus, online, City "Berlin", SecureCore), `DE-FREE#1` (tier Free, online, City "Berlin"). Cases:
  - `fastest` for a free user → picks a free online server.
  - `country:US` for a Plus user → best US online server.
  - `country:US` + `filters=["p2p"]` → `US#1`.
  - `city:US/new york` (lowercase) for Plus → matches `US#1` by case-insensitive City.
  - `city:US/Nowhere` → error, not a paid-plan error.
  - `server:US#3` → error "offline".
  - `server:DE#1` for a **free** user → `errors.Is(err, ErrNeedsPaid)` true (tier too high).
  - `country:DE` + `filters=["secure_core"]` for a **free** user when only `DE#1` (Plus) qualifies → `ErrNeedsPaid` (second pass matches ignoring tier).
  - `country:DE` + `filters=["tor"]` (no Tor server at all) → "No online server matches this profile", NOT `ErrNeedsPaid`.
  - `server:DOES-NOT-EXIST` → clear not-found error.
  - Error messages name the profile and reason (§12).

- [ ] **Step 2 — run (expect FAIL).** `go test ./internal/profile/` → package/symbols missing. Expected.

- [ ] **Step 3 — implement `resolve.go`:**
  ```go
  package profile

  import (
      "errors"
      "fmt"
      "strings"

      "github.com/YourDoritos/pvpn/internal/api"
      "github.com/YourDoritos/pvpn/internal/config"
  )

  // ErrNeedsPaid marks a profile that only matches servers above the user's
  // tier (the TUI marks these). Wrapped in a descriptive error.
  var ErrNeedsPaid = errors.New("needs a paid plan")

  // Resolve picks the server for p from servers, for a user of userTier.
  // On failure it returns a descriptive error; ErrNeedsPaid is wrapped when a
  // match exists only above the user's tier (§9.2).
  func Resolve(servers []api.LogicalServer, p config.ProfileConfig, userTier int) (*api.LogicalServer, error) {
      kind, arg := splitTarget(p.Target)
      feat := filterFeatures(p.Filters)
      switch kind {
      case "fastest":
          return resolveFilter(servers, api.ServerFilter{OnlineOnly: true,
              SecureCore: feat.sc, P2P: feat.p2p, Tor: feat.tor, Streaming: feat.stream}, userTier, p.Name)
      case "country":
          return resolveFilter(servers, api.ServerFilter{Country: arg, OnlineOnly: true,
              SecureCore: feat.sc, P2P: feat.p2p, Tor: feat.tor, Streaming: feat.stream}, userTier, p.Name)
      case "city":
          cc, city, ok := splitCity(arg)
          if !ok {
              return nil, fmt.Errorf("profile %q: invalid city target %q", p.Name, p.Target)
          }
          f := api.ServerFilter{Country: cc, OnlineOnly: true,
              SecureCore: feat.sc, P2P: feat.p2p, Tor: feat.tor, Streaming: feat.stream}
          if s := firstCity(api.FilterServers(servers, f, userTier), city); s != nil {
              return s, nil
          }
          if s := firstCity(api.FilterServers(servers, f, api.ServerTierVisionary), city); s != nil {
              return nil, fmt.Errorf("profile %q: %w", p.Name, ErrNeedsPaid)
          }
          return nil, fmt.Errorf("profile %q: no online server matches this profile", p.Name)
      case "server":
          s := api.FindServerByName(servers, arg)
          if s == nil {
              return nil, fmt.Errorf("profile %q: server %q not found", p.Name, arg)
          }
          if !s.IsOnline() {
              return nil, fmt.Errorf("profile %q: server %q is offline", p.Name, arg)
          }
          if s.EffectiveTier() > userTier {
              return nil, fmt.Errorf("profile %q: server %q %w", p.Name, arg, ErrNeedsPaid)
          }
          return s, nil
      default:
          return nil, fmt.Errorf("profile %q: invalid target %q", p.Name, p.Target)
      }
  }

  func resolveFilter(servers []api.LogicalServer, f api.ServerFilter, userTier int, name string) (*api.LogicalServer, error) {
      if s := api.FindFastestServer(servers, f, userTier); s != nil {
          return s, nil
      }
      if s := api.FindFastestServer(servers, f, api.ServerTierVisionary); s != nil {
          return nil, fmt.Errorf("profile %q: %w", name, ErrNeedsPaid)
      }
      return nil, fmt.Errorf("profile %q: no online server matches this profile", name)
  }
  ```
  Helpers (all pure): `splitTarget` → (kind,arg) by the `:` prefix, `fastest` → ("fastest",""); `splitCity("US/New York")` → ("US","New York",true); `firstCity(list, city)` returns the first `*LogicalServer` whose `strings.EqualFold(City, city)`; `filterFeatures(p.Filters)` maps `"p2p"|"secure_core"|"tor"|"streaming"` to a small struct of bools. (`config.ProfileConfig` filters are already validated in Task 0, but be defensive — ignore unknown strings.)

- [ ] **Step 4 — run (expect PASS).** `go test ./internal/profile/`.

- [ ] **Step 5 — gate + commit.** gofmt/vet/lint on `internal/profile`. Commit: `feat(m3): profile resolver (target parse + tier-aware two-pass)`.

**Review:** substantive.

---

## Task 2: IPC — `ConnectParams.Profile` + live-stats fields

Spec §9.3, §10. **Host-unit-testable (JSON back-compat).**

**Files:**
- Modify: `internal/ipc/protocol.go`, `internal/ipc/client.go`
- Modify: `internal/ipc/protocol_test.go`

**Context:** `ConnectParams.Mode` and `StatusData.{Mode,ProxySOCKS5,ProxyHTTP}` already arrived in M1 (confirmed in protocol.go). All additions use `omitempty` so an older `pvpnctl` omits/ignores them and a newer one defaults cleanly when the daemon omits them.

**Steps:**

- [ ] **Step 1 — write failing tests.** In `protocol_test.go`: (a) marshalling a zero-value `StatusData` still omits all new fields (`rx_rate`, `tx_rate`, `latency_ms`, `exit_ip`, `proxy_active`), so old clients see the same wire shape; (b) unmarshalling a JSON blob that LACKS the new fields yields zero values without error (forward-compat); (c) a round-trip of `ConnectParams{Server:"x", Profile:"US P2P"}` preserves `profile`, and an empty `Profile` is omitted; (d) `StatsUpdateData` round-trips the three new fields.

- [ ] **Step 2 — run (expect FAIL).**

- [ ] **Step 3 — implement.** Add to `ConnectParams`: `Profile string `json:"profile,omitempty"` // named profile (§9.3); overrides server/protocol/mode`. Add to `StatusData`:
  ```go
  RxRate      int64  `json:"rx_rate,omitempty"`      // bytes/s, averaged over 3 samples
  TxRate      int64  `json:"tx_rate,omitempty"`      // bytes/s
  LatencyMS   int64  `json:"latency_ms,omitempty"`   // DNS probe RTT to tunnel DNS
  ExitIP      string `json:"exit_ip,omitempty"`      // connected server's listed exit IP
  ProxyActive int    `json:"proxy_active,omitempty"` // open proxied connections (proxy mode)
  ```
  Add to `StatsUpdateData`: `RxRate int64 `json:"rx_rate,omitempty"``, `TxRate int64 `json:"tx_rate,omitempty"``, `LatencyMS int64 `json:"latency_ms,omitempty"``. Change `client.go` `Connect`:
  ```go
  func (c *Client) Connect(server, protocol, mode, profile string) error {
      resp, err := c.Do("connect", ConnectParams{Server: server, Protocol: protocol, Mode: mode, Profile: profile})
      ...
  }
  ```

- [ ] **Step 4 — fix callers so the build stays green.** `grep -rn "\.Connect(" cmd/ internal/` and add the new `profile` arg (pass `""`) at each existing call (`cmd/pvpnctl/main.go` `cmdConnect`, any TUI call). Full wiring of the real profile value lands in Tasks 6/7/8; here just keep the signature consistent with `""`.

- [ ] **Step 5 — run (expect PASS) + gate + commit.** `go test ./internal/ipc/ ./...` (build only for callers), gofmt/vet/lint. Commit: `feat(m3): IPC profile param + live-stats fields (backward-compatible)`.

**Review:** quick.

---

## Task 3: Proxy — active-connection counter

Spec §10 (`proxy_active`). **Host-unit-testable.**

**Files:**
- Modify: `internal/proxy/server.go`
- Modify: `internal/proxy/server_test.go`

**Context:** `Server.serve` spawns one goroutine per accepted connection (`h(s.ctx, conn, dp)`). An `atomic.Int64` incremented before `h` and decremented after gives the live count of in-flight proxied connections, with no lock contention on the hot path.

**Steps:**

- [ ] **Step 1 — write failing test.** In `server_test.go`: start a `Server` on loopback with a fake `DialerProvider` whose handler blocks on a channel; dial N clients; poll `ActiveConns()` until it reaches N (with a timeout); release the channel; assert it returns to 0. Keep it hermetic (loopback listeners, no tunnel). Assert `ActiveConns()==0` before any connection.

- [ ] **Step 2 — run (expect FAIL)** (`ActiveConns` undefined).

- [ ] **Step 3 — implement.** Add `active atomic.Int64` to `Server`; in the per-connection goroutine in `serve`:
  ```go
  go func() {
      defer s.wg.Done()
      s.active.Add(1)
      defer s.active.Add(-1)
      _ = h(s.ctx, conn, dp)
  }()
  ```
  Add `func (s *Server) ActiveConns() int { return int(s.active.Load()) }`. Import `sync/atomic`.

- [ ] **Step 4 — run (expect PASS) + gate + commit.** `go test ./internal/proxy/` (+ `-race`). Commit: `feat(m3): proxy active-connection counter`.

**Review:** quick.

---

## Task 4: Stats math — rate averaging + latency timing core

Spec §10 (`rx_rate`/`tx_rate` "averaged over 3 samples"; `latency_ms`). **Host-unit-testable.**

**Files:**
- Create: `internal/daemon/stats.go`
- Create: `internal/daemon/stats_test.go`

**Context:** Pure logic only; the daemon wiring (feeding samples, running the probe) is Task 6. Rates are bytes/s from successive `Stats()` deltas averaged over the last up-to-3 intervals. The averaging must tolerate irregular tick spacing (a 2 s ticker, but wake/skip gaps happen) and counter resets (reconnect sets rx/tx back to 0 → treat a negative delta as 0, not a huge spike).

**Steps:**

- [ ] **Step 1 — write failing tests.** `stats_test.go`:
  - `rateTracker`: feed samples `(rx,tx,t)` at fixed 2 s spacing with linear growth → `Rates()` returns the expected bytes/s for rx and tx; fewer than 2 samples → `(0,0)`; a counter reset (rx drops) → that interval contributes 0, not negative; averaging uses only the last 3 intervals (older samples dropped). Use an injected clock (`time.Time` values passed in), no real sleeps.
  - `measureLatency`: given a `probe func(context.Context) error` that a fake clock advances by a known duration, returns that duration in ms; a probe error → `(0, err)`; respects context cancellation.

- [ ] **Step 2 — run (expect FAIL).**

- [ ] **Step 3 — implement `stats.go`:**
  ```go
  package daemon

  import (
      "context"
      "time"
  )

  type rateSample struct {
      rx, tx int64
      at     time.Time
  }

  // rateTracker averages byte-rate over the last few intervals (§10).
  type rateTracker struct {
      samples []rateSample // most recent last; capped at maxRateSamples
  }

  const maxRateSamples = 4 // 4 samples => up to 3 intervals

  func (t *rateTracker) Reset() { t.samples = t.samples[:0] }

  func (t *rateTracker) Add(rx, tx int64, at time.Time) {
      t.samples = append(t.samples, rateSample{rx, tx, at})
      if len(t.samples) > maxRateSamples {
          t.samples = t.samples[len(t.samples)-maxRateSamples:]
      }
  }

  // Rates returns averaged rx/tx bytes per second over the retained intervals.
  func (t *rateTracker) Rates() (rxRate, txRate int64) {
      if len(t.samples) < 2 {
          return 0, 0
      }
      var rxSum, txSum, secs float64
      for i := 1; i < len(t.samples); i++ {
          dt := t.samples[i].at.Sub(t.samples[i-1].at).Seconds()
          if dt <= 0 {
              continue
          }
          rxSum += nonNegDelta(t.samples[i].rx, t.samples[i-1].rx)
          txSum += nonNegDelta(t.samples[i].tx, t.samples[i-1].tx)
          secs += dt
      }
      if secs == 0 {
          return 0, 0
      }
      return int64(rxSum / secs), int64(txSum / secs)
  }

  func nonNegDelta(cur, prev int64) float64 {
      if cur < prev { // counter reset (reconnect)
          return 0
      }
      return float64(cur - prev)
  }

  // measureLatency times one probe. probe should perform the DNS query; now is
  // injectable for tests.
  func measureLatency(ctx context.Context, now func() time.Time, probe func(context.Context) error) (int64, error) {
      start := now()
      if err := probe(ctx); err != nil {
          return 0, err
      }
      ms := now().Sub(start).Milliseconds()
      if ms < 0 {
          ms = 0
      }
      return ms, nil
  }
  ```

- [ ] **Step 4 — run (expect PASS) + gate + commit.** `go test ./internal/daemon/ -run 'Rate|Latency'`. Commit: `feat(m3): rate-averaging + latency timing core`.

**Review:** quick.

---

## Task 5: Connection — exit IP, proxy-active count, latency net accessor

Spec §10. **Host-unit-testable core; live DNS probe deferred to manual check.**

**Files:**
- Modify: `internal/vpn/connection.go`
- Modify: an existing `internal/vpn/*_test.go` (or add `connection_stats_test.go`)

**Context:** `ConnectionInfo.ServerIP` is the *entry* IP (`ps.EntryIP`). The exit IP is `server.BestServer().ExitIP`, chosen at connect time in both `doConnect` (tunnel, ~line 336/432) and `doConnectProxy` (~line 610/680). The proxy server (Task 3) exposes `ActiveConns()`. `currentNet()` returns the netstack `*netstack.Net` in proxy mode (nil in tunnel mode) and is the handle for a proxy-mode DNS probe.

**Steps:**

- [ ] **Step 1 — write failing test.** Unit-test the pure accessors: construct a `Connection`, set `c.info.ExitIP = "203.0.113.9"`, assert `Info().ExitIP` returns it; with `c.proxy == nil` assert `ProxyActiveConns() == 0`; assert `LatencyNet()` is nil when `proxyTun` is nil. (Full exit-IP population through a real connect is covered by the E2E/manual path.)

- [ ] **Step 2 — run (expect FAIL).**

- [ ] **Step 3 — implement.**
  - Add `ExitIP string` to `ConnectionInfo` (documented: server's listed exit IP; may differ from the public IP for Secure Core).
  - In both connect paths, where `ps := server.BestServer()` and `info`/`c.info` is built, set `ExitIP: ps.ExitIP` (tunnel path ConnectionInfo literals at ~line 432 area and the final `c.info = ConnectionInfo{... ServerIP: ps.EntryIP ...}` at ~line 587; proxy path at ~line 680/739). Keep `ServerIP` = `ps.EntryIP` unchanged.
  - Add:
    ```go
    // ProxyActiveConns reports open proxied connections (0 in tunnel mode or when idle).
    func (c *Connection) ProxyActiveConns() int {
        c.mu.RLock()
        p := c.proxy
        c.mu.RUnlock()
        if p == nil {
            return 0
        }
        return p.ActiveConns()
    }

    // LatencyNet returns the netstack handle for a proxy-mode DNS probe, or nil
    // in tunnel mode (where the probe uses the host resolver).
    func (c *Connection) LatencyNet() *netstack.Net { return c.currentNet() }
    ```

- [ ] **Step 4 — run (expect PASS) + gate + commit.** `go test ./internal/vpn/ -run Stats` plus the full `go test ./internal/vpn/` (+ `-race`) to confirm no regression. Commit: `feat(m3): connection exit-IP, proxy-active count, latency net accessor`.

- [ ] **Manual-verification note (Patrick):** On a live macOS connection, `exit_ip` should equal the server's listed exit IP for a normal server, and for a Secure Core server the externally-observed exit IP should match it too (spec gate G1(c); one-off manual check, not product behaviour).

**Review:** quick.

---

## Task 6: Daemon wiring — profile resolution, effective overrides, stats sources, auto-connect

Spec §9.2, §9.3, §10, §12. **Host-unit-testable builders; live latency/exit_ip need a connection (manual).**

**Files:**
- Modify: `internal/daemon/daemon.go`
- Modify: `internal/daemon/daemon_proxy_test.go` (or a new `daemon_profile_test.go`)

**Context:** `cmdConnect` resolves the server synchronously (so errors reach the client) then spawns `doConnect` in the background. `doConnect` calls `d.cfg.Reload()` at the start to pick up TUI changes, derives `certFeatures`/`killSwitch` from `d.cfg`, and at the end reloads again only to persist `Server.LastServer/LastCountry/History`. Profiles must (a) resolve from a FRESH config, (b) override `mode`/`protocol`/`netshield`/`port_forwarding`/`killswitch` for THIS connect only — never persisted to the global `[features]`/`[connection]`.

**Design (zero-regression):**
- A small value type carries the per-connect overrides:
  ```go
  // featureOverride holds profile fields that override globals for one connect.
  // A nil pointer / "" means "inherit". nil *featureOverride = no profile.
  type featureOverride struct {
      protocol  string
      mode      string
      netshield *int
      portFwd   *bool
      killSw    *bool
  }
  ```
- `doConnect` signature becomes `doConnect(server *api.LogicalServer, protocol, mode string, ov *featureOverride) error`. When `ov == nil` it behaves EXACTLY as today (the non-profile path). When non-nil, after building `certFeatures`/`killSwitch` from the reloaded `d.cfg`, apply the set override fields. `protocol`/`mode` args already carry the resolved values (override or global) from the caller. The final Save still writes only `Server.*` fields — overrides never persist.

**Steps:**

- [ ] **Step 1 — write failing tests.**
  - `TestResolveProfileConnect`: with a daemon holding a fixture `serverList` and a `cfg` containing a valid profile, a `ConnectParams{Profile:"X"}` resolves to the expected server and overrides (unit-test a new helper `buildProfileConnect(p ConnectParams) (*api.LogicalServer, string, string, *featureOverride, error)` that does Reload→find profile→`profile.Resolve`→build override). Error cases: unknown profile name lists available names; unresolvable profile returns the resolver's error (needs-paid / no-match) verbatim.
  - `TestApplyOverride`: building `certFeatures`/`killSwitch` with `ov == nil` equals the pure-`d.cfg` result (regression guard); with `ov.netshield` set, only NetShield changes; `ov.killSw=false` forces killswitch off; in proxy mode killswitch is always off regardless of `ov`.
  - `TestStatusIncludesStats`: given a daemon with a fake connected `conn` (reusing the existing daemon test harness) and a seeded `rateTracker`, `cmdStatus` returns `RxRate`/`TxRate`/`ExitIP`/`ProxyActive` (proxy mode) / `LatencyMS`. (Latency value here comes from the stored field, not a live probe.)

  Reuse patterns from `internal/daemon/daemon_proxy_test.go` and `initretry_test.go`.

- [ ] **Step 2 — run (expect FAIL).**

- [ ] **Step 3 — implement.**
  - Add daemon fields (guarded by `d.mu`): `rates rateTracker`, `latencyMS int64`. Reset `d.rates.Reset()` and `d.latencyMS = 0` at the top of `doConnect` (new connection).
  - `cmdConnect`: if `p.Profile != ""`, call `buildProfileConnect(p)`; on error return `&ipc.Response{OK:false, Error: err.Error()}`. Otherwise keep the existing server/protocol/mode resolution and pass `ov = nil`. Launch the existing background `doConnect(server, protocol, mode, ov)`.
  - `buildProfileConnect`: `d.cfg.Reload()`; find the profile in `d.cfg.Profiles` by case-insensitive name; if absent → `fmt.Errorf("unknown profile %q (available: %s)", p.Profile, names)`; `server, err := profile.Resolve(d.serverList, prof, d.userTier())` (return err as-is for §12 messages); compute `protocol := firstNonEmpty(prof.Protocol, d.cfg.Connection.Protocol)`, `mode := resolveMode(prof.Mode, resolveMode(p.Mode, d.cfg.Connection.Mode))` (profile mode wins, then request `--mode`, then config); build `ov` from the profile's non-nil fields.
  - `doConnect`: change signature; after `d.cfg.Reload()` build `certFeatures`/`killSwitch` as today, then `applyOverride(&certFeatures, &killSwitch, ov)` when `ov != nil` (and force `killSwitch=false` in proxy mode, as the existing code already does at line ~672). Everything else unchanged.
  - `doAutoConnect`: if `d.cfg.Connection.AutoConnectProfile != ""`, resolve it via the profile path (find + `profile.Resolve` + overrides) and `doConnect(server, protocol, mode, ov)`; log and return on resolver error. Else keep the existing smart auto-connect unchanged.
  - `cmdStatus` (connected branch): after setting rx/tx bytes, read `d.mu` to set `data.RxRate, data.TxRate = d.rates.Rates()`, `data.LatencyMS = d.latencyMS`, `data.ExitIP = info.ExitIP`; if `data.Mode == "proxy"` set `data.ProxyActive = conn.ProxyActiveConns()`.
  - `broadcastStats`: after fetching `stats`, `d.mu.Lock(); d.rates.Add(stats.RxBytes, stats.TxBytes, time.Now()); rx, tx := d.rates.Rates(); d.mu.Unlock()`, and include `RxRate: rx, TxRate: tx, LatencyMS: d.latencyMS` in the `StatsUpdateData` event.
  - **Latency ticker:** add `go d.probeLatencyLoop(conn)` alongside `go d.broadcastStats()` in `doConnect`. The loop ticks every 10 s (§10), builds a `probe`:
    - proxy mode: `n := conn.LatencyNet(); if n != nil { probe = func(ctx) error { _, err := n.LookupContextHost(ctx, "proton.me"); return err } }`
    - tunnel mode: `probe = func(ctx) error { _, err := net.DefaultResolver.LookupHost(ctx, "proton.me"); return err }` (host stack, which points at the tunnel DNS while connected)
    Call `measureLatency(ctx, time.Now, probe)` with a per-probe timeout (e.g. 3 s); store `d.latencyMS` under `d.mu`; stop when `conn.State() != StateConnected` or `d.ctx` is done (mirror `broadcastStats`'s guards). Reuse the `proxyProbeHost` value for the name.

- [ ] **Step 4 — run (expect PASS) + gate.** `go test ./internal/daemon/` (+ `-race`), full `go test ./...`, gofmt/vet/lint, `go build` on both OSes.

- [ ] **Step 5 — commit.** `feat(m3): daemon profile resolution + live-stats sources + auto_connect_profile`.

- [ ] **Manual-verification note (Patrick):** On a live connection, `pvpnctl status --json` (Task 7) should show non-zero `latency_ms` within ~10 s, plausible `rx_rate`/`tx_rate` under load, the server's `exit_ip`, and (proxy mode, with a client driving traffic) a non-zero `proxy_active`. Verify both tunnel and proxy modes; verify `connect --profile` and boot auto-connect with `auto_connect_profile`.

**Review:** substantive (the override/no-regression split is the sensitive part).

---

## Task 7: CLI — `profiles`, `connect --profile`, `status --json`

Spec §9.3, §10. **Host-unit-testable.**

**Files:**
- Modify: `cmd/pvpnctl/main.go`, `cmd/pvpnctl/main_test.go`

**Context:** `pvpnctl` output stays English (scripts parse it; see i18n package doc). `connectOpts` is a comparable struct used with `!=` in the existing test — adding a `profile string` field keeps it comparable. `pvpnctl profiles` reads the group-readable config directly (`config.Load()`); it does not need the daemon for the list, but the resolver's live "needs paid plan" state does — for M3 `profiles` lists the saved profiles + load-time warnings (resolution happens at connect).

**Steps:**

- [ ] **Step 1 — write failing tests.** In `main_test.go`:
  - extend `TestParseConnectArgs` with `{"--profile US P2P"}` → `connectOpts{server:"fastest", profile:"US P2P"}`, and `--profile` with a missing value → error.
  - `TestStatusJSON`: a helper `formatStatusJSON(status *ipc.StatusData) (string, error)` returns valid JSON containing all fields incl. the new ones; unit-test it on a populated `StatusData`.
  - `TestProfilesOutput`: a helper `renderProfiles(cfg *config.Config) string` prints each profile (name, target, filters, overrides) and a WARNINGS section listing `ProfileWarnings` (profile + key + reason); unit-test on a `Config` with one profile + one warning.

- [ ] **Step 2 — run (expect FAIL).**

- [ ] **Step 3 — implement.**
  - `connectOpts` gains `profile string`; `parseConnectArgs` handles `--profile <name>` (error if the value is missing, like `--mode`). When `--profile` is set, leave `server` as-is; the daemon ignores server/protocol/mode-from-flags in favour of the profile (document in usage).
  - `cmdConnect` passes `opts.profile` to `client.Connect(opts.server, opts.protocol, opts.mode, opts.profile)`. Message: when a profile is set, print `Connecting via profile %q...`.
  - `cmdStatus`: detect `--json` in `os.Args[2:]` (alongside the existing `--format waybar`) → print `formatStatusJSON(status)` (indented JSON of the full `*ipc.StatusData`) and return.
  - New top-level command `profiles`: it does NOT need the daemon — handle it before/independently of `ipc.Dial` by loading `config.Load()` and printing `renderProfiles(cfg)`. (Mirror the version/help early-return so it works when `pvpnd` is down; note the config may be group-readable only — surface `config.Load`'s existing group-permission error message as-is.)
  - Update `usage()`: add `profiles`, `connect --profile <name>`, `status --json`.

- [ ] **Step 4 — run (expect PASS) + gate + commit.** `go test ./cmd/pvpnctl/`, gofmt/vet/lint. Commit: `feat(m3): pvpnctl profiles, connect --profile, status --json`.

**Review:** quick.

---

## Task 8: TUI — Profiles tab (list / connect / edit / delete)

Spec §9.3 (D8). **Interactive flows = manual; pure helpers unit-tested.**

**Files:**
- Modify: `internal/tui/app.go`
- Create: `internal/tui/profiles.go`, `internal/tui/profiles_test.go`
- Modify: `internal/i18n/locales/{en,de,fr}.toml`

**Context:** Tabs are keyed `1/2/3` and declared in `RenderNav` + the global `switch msg.String()` in `app.go`. The i18n parity test's regex only recognises prefixes `nav|app|login|status|servers|settings`, so the Profiles tab uses `nav.profiles` for the tab label and the **`settings.`** prefix for its body strings (it is config-editing UI, like Settings). Settings writes `config.toml` via `cfg.Save()` then `dc.NotifySettingsChanged()`; the Profiles tab does the same for add/edit/delete (D8). Keybindings inside a view do not clash with the global `1/2/3/4` because the global switch only fires when `!a.inputFocused()` and the tab is already active.

**Steps:**

- [ ] **Step 1 — write failing tests (pure helpers).** `profiles_test.go`:
  - `TestProfilesModel_ListAndWarnings`: `NewProfilesModel(cfg)` with 2 profiles + 1 warning lists both and surfaces the warning line; a profile the resolver would mark needs-paid renders a marker (the model stores a `needsPaid` flag the view shows — the resolver check is done against the daemon's server list when available, otherwise omitted).
  - `TestProfilesModel_DeleteWritesConfig`: deleting the selected profile removes it from `cfg.Profiles` and calls `Save` (use `setTestPaths` from the config package via a temp dir, or inject a save func); assert the on-disk config no longer contains it and `[proxy]` + other profiles survive (round-trip guard).
  - `TestProfilesModel_AddValidation`: adding a profile with a duplicate (case-insensitive) name or an empty name is rejected in-model before Save.

- [ ] **Step 2 — run (expect FAIL).**

- [ ] **Step 3 — implement `profiles.go`.** A `ProfilesModel` following the `SettingsModel` shape: a selectable list of `cfg.Profiles`, a details pane, and an edit form (name, target, filters, mode, protocol, netshield, port_forwarding, killswitch). Keys inside the tab (documented + in the README table): `up/down`/`j/k` select, `enter` connect via `dc.Connect("", "", "", profileName)`, `e` edit, `d` delete (with a confirm), `n` new. Add/edit/delete mutate `cfg.Profiles` then `cfg.Save()` + `dc.NotifySettingsChanged()`. Pure helpers (`renderList`, `validateNew`, `applyDelete`) are what the tests call; the Bubble Tea `Update`/`View` glue is thin.

- [ ] **Step 4 — wire into `app.go`.** Add `ViewProfiles` to the `View` enum; add `profiles ProfilesModel` to `App`; add `case "4": a.view = ViewProfiles; a.profiles = NewProfilesModel(a.cfg); ...` to the global switch (guarded by `a.authenticated && !a.inputFocused()`); add `{"4", i18n.T("nav.profiles"), ViewProfiles}` to `RenderNav`'s `tabs`; route `Update`/`View` to the profiles model when active. Confirm the nav bar still fits 80 cols (four tabs + brand); if tight, the fit is validated by running the TUI (manual) — the i18n `TestStringsFit` covers the string lengths.

- [ ] **Step 5 — i18n.** Add keys to en/de/fr: `nav.profiles`; `settings.profiles_title`, `settings.profile_target`, `settings.profile_filters`, `settings.profile_mode`, `settings.profile_protocol`, `settings.profile_netshield`, `settings.profile_pf`, `settings.profile_ks`, `settings.profile_inherit` ("inherit"), `settings.profile_needs_paid`, `settings.profiles_warning`, `settings.profiles_help` (key-hint line — keep within the settings box width per `fitLimits`), `settings.profiles_empty`. Every new en key MUST be referenced in `internal/tui/*.go` (else `TestNoUnusedKeys` fails) and present in de + fr (else `TestGermanComplete`/parity fails).

- [ ] **Step 6 — run.** `go test ./internal/tui/ ./internal/i18n/` (incl. `TestUsedKeysExist`, `TestNoUnusedKeys`, `TestNoUnknownKeys`, `TestGermanComplete`, `TestPlaceholdersMatch`, `TestStringsFit`). Gate + commit: `feat(m3): TUI Profiles tab (list/connect/edit/delete) + i18n`.

- [ ] **Manual-verification note (Patrick):** Run the TUI against the daemon: the Profiles tab (`4`) lists profiles, connects, edits and deletes; the nav bar renders cleanly at the default terminal width; needs-paid profiles are marked.

**Review:** substantive (config writes must round-trip; parity tests must pass).

---

## Task 9: TUI — "save as profile" on the server list + live stats on the status tab

Spec §9.3, §10. **Interactive flows = manual; pure helpers unit-tested.**

**Files:**
- Modify: `internal/tui/servers.go`, `internal/tui/status.go`, `internal/i18n/locales/{en,de,fr}.toml`, `README.md`
- Modify: `internal/tui/servers_helpers_test.go` (or a new `*_test.go`), `internal/tui/portdisplay_test.go`-style test for status

**Context:** The server view already uses keys `/ t s c p enter hjkl` and arrows. "Save as profile" needs a free, non-clashing key. Use **`S`** (shift-S; Bubble Tea delivers it distinct from lowercase `s` = Streaming filter). It pre-fills a new profile from the current selection + current filters + current global mode/protocol, then opens the Profiles edit form (or writes directly) and `Save()`s. The status tab (`status.go`) currently shows Upload/Download (bytes); add Rate, Latency and Exit IP rows fed from `StatusData` (initial + periodic poll) and `StatsUpdateData` (live). `SetConnectedFromDaemon`/`SetDaemonStats` are the entry points.

**Steps:**

- [ ] **Step 1 — write failing tests (pure helpers).**
  - `TestSaveAsProfile_PrefillsFromSelection`: a helper `profileFromSelection(selected *api.LogicalServer, filters serverFilters, mode, protocol string) config.ProfileConfig` yields `target = "server:<name>"` (or `country:CC` when "fastest"/no specific server), the active filters mapped to the filter list, and the current mode/protocol. Assert names are made unique against existing profiles (append a suffix when the default name clashes, case-insensitive).
  - `TestStatusShowsRatesLatencyExit`: a helper that formats the status rows renders Rate `↑<tx>/s ↓<rx>/s`, `Latency: <n> ms` (omitted when 0), and `Exit IP: <ip>` (omitted when empty) from a `StatusData`. Reuse `formatBytes`.

- [ ] **Step 2 — run (expect FAIL).**

- [ ] **Step 3 — implement.**
  - `servers.go`: add a `"S"` case in both `updateGrid` and `updateServerList` that builds the prefill via `profileFromSelection`, appends to `cfg.Profiles`, `cfg.Save()`, `dc.NotifySettingsChanged()`, and flashes a confirmation (reuse the existing status-line/flash mechanism if present, else a transient message). Add `"S"` to the filter/help footer line.
  - `status.go`: in `viewConnected`, add rows for Rate, Latency (when `>0`) and Exit IP (when non-empty); have `SetConnectedFromDaemon` copy `RxRate/TxRate/LatencyMS/ExitIP/ProxyActive` into the model, and `SetDaemonStats` accept the new `rx_rate/tx_rate/latency_ms` (extend its signature or add a sibling `SetDaemonRates`). In proxy mode, add a "Proxied connections: N" line (`ProxyActive`).
  - i18n keys (en/de/fr, referenced in code): `servers.save_profile` (footer/help, fits the sidebar), a flash string `servers.saved_profile`; `status.rate`, `status.latency`, `status.exit_ip`, `status.proxy_active`.

- [ ] **Step 4 — README key table.** Add rows: `4` → Profiles tab; `S` (server list) → Save as profile; Profiles-tab keys (`enter` connect, `e` edit, `d` delete, `n` new). Add short "Profiles" and "Live stats" subsections and document `pvpnctl profiles` / `connect --profile` / `status --json`. Confirm no key in the table clashes with an existing binding.

- [ ] **Step 5 — run.** `go test ./internal/tui/ ./internal/i18n/`. Gate + commit: `feat(m3): TUI save-as-profile + live stats on status tab + docs`.

- [ ] **Manual-verification note (Patrick):** In the TUI, `S` on a selected server creates a profile that appears in the Profiles tab; the status tab shows live rates, latency and exit IP (and proxied-connection count in proxy mode) on a real connection.

**Review:** substantive.

---

## Task 10: Docs, todo, and full-suite verification

**Not a code change beyond docs/todo.** **Verification task.**

**Files:**
- Modify: `README.md` (if any gaps remain after Task 9), `todo.md`

**Steps:**
- [ ] **Step 1 — todo + README.** Mark M3 items done in `todo.md`; ensure README documents profiles (schema, resolution, auto-connect), live stats fields, and the new CLI/TUI surfaces. Note the D12 skip-with-warning behaviour and that `status --json` emits every field.
- [ ] **Step 2 — full dual-OS gate.** Run and paste output:
  - `gofmt -l .` (empty)
  - `go vet ./...`
  - `go build ./...` and `GOOS=linux go build ./...`
  - `go test ./...`
  - `go test -race ./...`
  - `golangci-lint run` (v2.12.2)
  - `go mod tidy && git diff --exit-code go.mod go.sum` (no change expected — M3 adds no new dependency)
- [ ] **Step 3 — commit.** `docs(m3): profiles + live stats docs; todo upkeep`.

- [ ] **Manual checklist (Patrick, macOS, real Proton account):** Per spec §14 — connect via a profile in both tunnel and proxy mode; verify skip-with-warning on a deliberately malformed `[[profile]]` (daemon still starts, `pvpnctl profiles` shows the warning); boot auto-connect with `auto_connect_profile`; confirm `exit_ip` matches the server (incl. a Secure Core server, gate G1(c)); confirm latency/rates/proxy_active update live.

**Review:** verification gate.

---

## Notes on ordering & review

Pure-logic, host-unit-testable tasks (0 config, 1 resolver, 2 IPC, 3 proxy counter, 4 stats math, 7 CLI) come before the wiring (5 connection, 6 daemon) and the TUI (8, 9). Each task is a self-contained, reviewable change. Tasks 5, 6, 8, 9 have unit-testable cores plus a manual-verification note for the parts that need a live connection or interactive terminal.
