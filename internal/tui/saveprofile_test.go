package tui

// Pure-helper tests for the server-list "save as profile" action (S).
// The interactive key flow (pressing S, the on-disk Save) is exercised
// manually; here we pin the prefill mapping and the case-insensitive
// unique-name suffixing.

import (
	"testing"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
)

func TestSaveAsProfile_PrefillsFromSelection(t *testing.T) {
	// A specific server (drilled into a country list) pins a server:NAME
	// target named after the server, and carries the active filters plus the
	// current global mode/protocol.
	sel := &api.LogicalServer{Name: "US#1", ExitCountry: "US"}
	p := profileFromSelection(sel, false, serverFilters{p2p: true, secureCore: true}, "proxy", "wireguard")
	if p.Target != "server:US#1" {
		t.Errorf("server target = %q, want %q", p.Target, "server:US#1")
	}
	if p.Name != "US#1" {
		t.Errorf("server name = %q, want %q", p.Name, "US#1")
	}
	if got := p.Filters; len(got) != 2 || got[0] != "p2p" || got[1] != "secure_core" {
		t.Errorf("filters = %v, want [p2p secure_core]", got)
	}
	if p.Mode != "proxy" || p.Protocol != "wireguard" {
		t.Errorf("mode/protocol = %q/%q, want proxy/wireguard", p.Mode, p.Protocol)
	}

	// A country card (grid mode) yields a re-resolving country:CC target so
	// the saved profile tracks the fastest server in that country.
	byCountry := profileFromSelection(sel, true, serverFilters{}, "", "")
	if byCountry.Target != "country:US" {
		t.Errorf("country target = %q, want %q", byCountry.Target, "country:US")
	}
	if byCountry.Name != "US" {
		t.Errorf("country name = %q, want %q", byCountry.Name, "US")
	}
	if len(byCountry.Filters) != 0 {
		t.Errorf("no-filter profile carried filters %v", byCountry.Filters)
	}
	if byCountry.Mode != "" || byCountry.Protocol != "" {
		t.Errorf("empty global mode/protocol should stay inherit, got %q/%q", byCountry.Mode, byCountry.Protocol)
	}

	// No selection at all (quick-connect) falls back to a fastest profile.
	fastest := profileFromSelection(nil, false, serverFilters{}, "", "")
	if fastest.Target != "fastest" || fastest.Name != "Fastest" {
		t.Errorf("nil selection = %q/%q, want fastest/Fastest", fastest.Target, fastest.Name)
	}
}

func TestSaveAsProfile_UniqueName(t *testing.T) {
	existing := []config.ProfileConfig{{Name: "US#1"}}
	if got := uniqueProfileName(existing, "US#1"); got != "US#1 (2)" {
		t.Errorf("first clash = %q, want %q", got, "US#1 (2)")
	}
	// Case-insensitive clash.
	ci := []config.ProfileConfig{{Name: "us#1"}}
	if got := uniqueProfileName(ci, "US#1"); got != "US#1 (2)" {
		t.Errorf("case-insensitive clash = %q, want %q", got, "US#1 (2)")
	}
	// Skips an already-taken suffix.
	two := []config.ProfileConfig{{Name: "US#1"}, {Name: "US#1 (2)"}}
	if got := uniqueProfileName(two, "US#1"); got != "US#1 (3)" {
		t.Errorf("second clash = %q, want %q", got, "US#1 (3)")
	}
	// A free name is returned unchanged.
	if got := uniqueProfileName(existing, "Brand New"); got != "Brand New" {
		t.Errorf("free name = %q, want unchanged", got)
	}
}
