package tui

// Pure-helper tests for the Profiles tab. The interactive Bubble Tea glue
// (edit form navigation, live connect) is exercised manually; here we pin
// the list/warning rendering, the needs-paid marker, the delete→Save path
// (with a real on-disk TOML round-trip), and the add/edit name validation.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/i18n"
)

func TestProfilesModel_ListAndWarnings(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	cfg := &config.Config{
		Profiles: []config.ProfileConfig{
			{Name: "US Fast", Target: "fastest"},
			{Name: "DE SC", Target: "country:DE", Filters: []string{"secure_core"}},
		},
		ProfileWarnings: []config.ProfileWarning{
			{Profile: "oops", Key: "netshield", Reason: "invalid value"},
		},
	}

	m := NewProfilesModel(cfg)
	out := m.renderList()
	if !strings.Contains(out, "US Fast") || !strings.Contains(out, "DE SC") {
		t.Errorf("list is missing profile names:\n%s", out)
	}
	// The skipped-profile warning must surface its profile + key.
	if !strings.Contains(out, "oops") || !strings.Contains(out, "netshield") {
		t.Errorf("profile warning not surfaced:\n%s", out)
	}
	// With no server list, nothing is marked needs-paid.
	if strings.Contains(out, i18n.T("settings.profile_needs_paid")) {
		t.Errorf("needs-paid marker shown without a server list:\n%s", out)
	}

	// A Secure-Core-only DE target resolves only to a Plus server; a free
	// user (tier 0) must see the needs-paid marker.
	servers := []api.LogicalServer{
		{Name: "US#1", ExitCountry: "US", Status: 1, Tier: api.ServerTierFree},
		{Name: "DE#1", ExitCountry: "DE", City: "Berlin", Status: 1, Tier: api.ServerTierPlus, Features: api.ServerFeatureSecureCore},
	}
	m.SetServerList(servers, api.ServerTierFree)
	out = m.renderList()
	if !strings.Contains(out, i18n.T("settings.profile_needs_paid")) {
		t.Errorf("needs-paid profile not marked:\n%s", out)
	}
}

func TestProfilesModel_DeleteWritesConfig(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	cfg := &config.Config{
		Proxy: config.ProxyConfig{Socks5Listen: "127.0.0.1:1080"},
		Profiles: []config.ProfileConfig{
			{Name: "delete-me", Target: "country:US"},
			{Name: "keep-me", Target: "fastest"},
		},
	}

	tmp := filepath.Join(t.TempDir(), "config.toml")
	saved := false
	m := NewProfilesModel(cfg)
	// Inject a save that performs the same wrapper-encode config.Save does,
	// to a temp file we can read back (config.Save targets /etc/pvpn).
	m.save = func() error {
		saved = true
		f, err := os.Create(tmp)
		if err != nil {
			return err
		}
		defer f.Close()
		wrapper := struct {
			*config.Config
			Profiles []config.ProfileConfig `toml:"profile,omitempty"`
		}{Config: cfg, Profiles: cfg.Profiles}
		return toml.NewEncoder(f).Encode(wrapper)
	}

	m.cursor = 0                       // "delete-me"
	m, _ = m.Update(runeKey('d'), nil) // open confirm
	if !m.confirmDelete {
		t.Fatal("pressing d did not open the delete confirmation")
	}
	m, _ = m.Update(runeKey('y'), nil) // confirm

	if !saved {
		t.Error("delete did not call Save")
	}
	if len(cfg.Profiles) != 1 || cfg.Profiles[0].Name != "keep-me" {
		t.Fatalf("in-memory profiles after delete = %+v, want only keep-me", cfg.Profiles)
	}

	data, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	disk := string(data)
	if strings.Contains(disk, "delete-me") {
		t.Errorf("deleted profile still on disk:\n%s", disk)
	}
	if !strings.Contains(disk, "keep-me") {
		t.Errorf("surviving profile missing from disk:\n%s", disk)
	}
	if !strings.Contains(disk, "127.0.0.1:1080") {
		t.Errorf("[proxy] section not preserved on disk:\n%s", disk)
	}
}

func TestProfilesModel_AddValidation(t *testing.T) {
	profiles := []config.ProfileConfig{
		{Name: "US", Target: "country:US"},
		{Name: "Fast", Target: "fastest"},
	}

	cases := []struct {
		name       string
		excludeIdx int
		wantOK     bool
	}{
		{"", -1, false},    // empty name rejected
		{"   ", -1, false}, // whitespace-only rejected
		{"us", -1, false},  // case-insensitive duplicate rejected
		{"US", -1, false},  // exact duplicate rejected
		{"Brand New", -1, true},
		{"US", 0, true},    // editing the profile that already owns the name
		{"fast", 0, false}, // renaming profile 0 to clash with profile 1
	}
	for _, c := range cases {
		if _, ok := validateProfileName(profiles, c.name, c.excludeIdx); ok != c.wantOK {
			t.Errorf("validateProfileName(%q, exclude=%d) ok=%v, want %v", c.name, c.excludeIdx, ok, c.wantOK)
		}
	}
}

// applyDelete is defensive against out-of-range indices and preserves order.
func TestApplyDelete(t *testing.T) {
	in := []config.ProfileConfig{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	got := applyDelete(in, 1)
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" {
		t.Errorf("applyDelete(idx 1) = %+v", got)
	}
	if n := len(applyDelete(in, 9)); n != 3 {
		t.Errorf("out-of-range delete changed length to %d", n)
	}
}
