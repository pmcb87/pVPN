package config

import (
	"os"
	"strings"
	"testing"
)

// writeCfg writes raw TOML to the (test) config file path.
func writeCfg(t *testing.T, body string) {
	t.Helper()
	setTestPaths(t)
	if err := os.WriteFile(ConfigFile(), []byte(body), 0660); err != nil {
		t.Fatal(err)
	}
}

func TestLoadProfiles_Valid(t *testing.T) {
	writeCfg(t, `
[[profile]]
name = "US P2P"
target = "country:US"
filters = ["p2p"]
netshield = 2

[[profile]]
name = "Swiss"
target = "server:CH#1"
killswitch = false
`)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.ProfileWarnings) != 0 {
		t.Fatalf("unexpected warnings: %+v", cfg.ProfileWarnings)
	}
	if len(cfg.Profiles) != 2 {
		t.Fatalf("got %d profiles, want 2", len(cfg.Profiles))
	}
	p := cfg.Profiles[0]
	if p.Name != "US P2P" || p.Target != "country:US" || len(p.Filters) != 1 || p.Filters[0] != "p2p" {
		t.Errorf("profile 0 = %+v", p)
	}
	if p.Netshield == nil || *p.Netshield != 2 {
		t.Errorf("profile 0 netshield = %v, want 2", p.Netshield)
	}
	if p.Mode != "" {
		t.Errorf("omitted mode = %q, want empty", p.Mode)
	}
	q := cfg.Profiles[1]
	if q.Target != "server:CH#1" || q.Killswitch == nil || *q.Killswitch {
		t.Errorf("profile 1 = %+v", q)
	}
	if q.Netshield != nil || q.PortForwarding != nil {
		t.Errorf("omitted pointer fields must stay nil: %+v", q)
	}
}

func TestLoadProfiles_SkipMalformedTypeMismatch(t *testing.T) {
	writeCfg(t, `
[[profile]]
name = "good"
target = "fastest"

[[profile]]
name = "bad"
target = "fastest"
netshield = "two"

[[profile]]
name = "good2"
target = "country:DE"
`)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load must not fail on a bad profile: %v", err)
	}
	if len(cfg.Profiles) != 2 || cfg.Profiles[0].Name != "good" || cfg.Profiles[1].Name != "good2" {
		t.Fatalf("profiles = %+v", cfg.Profiles)
	}
	if len(cfg.ProfileWarnings) != 1 {
		t.Fatalf("warnings = %+v", cfg.ProfileWarnings)
	}
	w := cfg.ProfileWarnings[0]
	if w.Profile != "bad" || !strings.Contains(w.Key, "netshield") {
		t.Errorf("warning = %+v", w)
	}
}

func TestLoadProfiles_SkipUnknownKey(t *testing.T) {
	writeCfg(t, `
[[profile]]
name = "odd"
target = "fastest"
bogus = true
`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles) != 0 {
		t.Fatalf("profiles = %+v", cfg.Profiles)
	}
	if len(cfg.ProfileWarnings) != 1 || cfg.ProfileWarnings[0].Key != "bogus" || cfg.ProfileWarnings[0].Profile != "odd" {
		t.Fatalf("warnings = %+v", cfg.ProfileWarnings)
	}
}

func TestLoadProfiles_SkipMissingName(t *testing.T) {
	writeCfg(t, `
[[profile]]
name = ""
target = "fastest"

[[profile]]
target = "fastest"
`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles) != 0 {
		t.Fatalf("profiles = %+v", cfg.Profiles)
	}
	if len(cfg.ProfileWarnings) != 2 {
		t.Fatalf("warnings = %+v", cfg.ProfileWarnings)
	}
	for _, w := range cfg.ProfileWarnings {
		if w.Key != "name" {
			t.Errorf("warning = %+v, want key name", w)
		}
	}
}

func TestLoadProfiles_SkipDuplicateNameCaseInsensitive(t *testing.T) {
	writeCfg(t, `
[[profile]]
name = "US"
target = "country:US"

[[profile]]
name = "us"
target = "country:DE"
`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles) != 1 || cfg.Profiles[0].Target != "country:US" {
		t.Fatalf("profiles = %+v", cfg.Profiles)
	}
	if len(cfg.ProfileWarnings) != 1 || cfg.ProfileWarnings[0].Profile != "us" || cfg.ProfileWarnings[0].Key != "name" {
		t.Fatalf("warnings = %+v", cfg.ProfileWarnings)
	}
}

func TestLoadProfiles_SkipBadTargetAndFilter(t *testing.T) {
	writeCfg(t, `
[[profile]]
name = "mars"
target = "planet:mars"

[[profile]]
name = "fruit"
target = "fastest"
filters = ["banana"]
`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles) != 0 {
		t.Fatalf("profiles = %+v", cfg.Profiles)
	}
	if len(cfg.ProfileWarnings) != 2 {
		t.Fatalf("warnings = %+v", cfg.ProfileWarnings)
	}
	if w := cfg.ProfileWarnings[0]; w.Profile != "mars" || w.Key != "target" {
		t.Errorf("warning 0 = %+v", w)
	}
	if w := cfg.ProfileWarnings[1]; w.Profile != "fruit" || w.Key != "filters" {
		t.Errorf("warning 1 = %+v", w)
	}
}

func TestSave_RoundTripsProfilesAndProxy(t *testing.T) {
	setTestPaths(t)

	ns := 1
	ks := false
	cfg := DefaultConfig()
	cfg.Proxy = ProxyConfig{Socks5Listen: "127.0.0.1:2080", HTTPListen: ""}
	cfg.Connection.AutoConnectProfile = "Work"
	cfg.Profiles = []ProfileConfig{
		{Name: "Work", Target: "city:CH/Zurich", Filters: []string{"secure_core"}, Mode: "proxy", Netshield: &ns, Killswitch: &ks},
		{Name: "Quick", Target: "fastest"},
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	raw, err := os.ReadFile(ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "[[profile]]"); n != 2 {
		t.Errorf("got %d [[profile]] blocks, want 2:\n%s", n, raw)
	}

	check := func(label string, got *Config) {
		t.Helper()
		if len(got.ProfileWarnings) != 0 {
			t.Fatalf("%s: warnings %+v", label, got.ProfileWarnings)
		}
		if got.Proxy != cfg.Proxy {
			t.Errorf("%s: proxy = %+v, want %+v", label, got.Proxy, cfg.Proxy)
		}
		if got.Connection.AutoConnectProfile != "Work" {
			t.Errorf("%s: auto_connect_profile = %q", label, got.Connection.AutoConnectProfile)
		}
		if len(got.Profiles) != 2 {
			t.Fatalf("%s: got %d profiles", label, len(got.Profiles))
		}
		w := got.Profiles[0]
		if w.Name != "Work" || w.Target != "city:CH/Zurich" || w.Mode != "proxy" ||
			len(w.Filters) != 1 || w.Filters[0] != "secure_core" ||
			w.Netshield == nil || *w.Netshield != 1 ||
			w.Killswitch == nil || *w.Killswitch || w.PortForwarding != nil || w.Protocol != "" {
			t.Errorf("%s: work profile = %+v", label, w)
		}
		q := got.Profiles[1]
		if q.Name != "Quick" || q.Target != "fastest" || q.Netshield != nil || q.Killswitch != nil ||
			q.PortForwarding != nil || q.Mode != "" || q.Protocol != "" || q.Filters != nil {
			t.Errorf("%s: quick profile = %+v (omitted fields must stay omitted)", label, q)
		}
	}

	got, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	check("first", got)

	// Second Save/Load must be idempotent.
	if err := got.Save(); err != nil {
		t.Fatalf("second Save: %v", err)
	}
	raw2, _ := os.ReadFile(ConfigFile())
	if string(raw2) != string(raw) {
		t.Errorf("second Save changed the file:\n--- first\n%s\n--- second\n%s", raw, raw2)
	}
	got2, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	check("second", got2)
}

func TestLoad_NoProfilesIsClean(t *testing.T) {
	writeCfg(t, "[connection]\nmode = \"proxy\"\n\n[proxy]\nsocks5_listen = \"127.0.0.1:1080\"\n")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Profiles) != 0 || len(cfg.ProfileWarnings) != 0 {
		t.Fatalf("profiles=%+v warnings=%+v", cfg.Profiles, cfg.ProfileWarnings)
	}
}
