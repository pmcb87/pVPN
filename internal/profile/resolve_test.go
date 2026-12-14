package profile

import (
	"errors"
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
)

// fixture returns a deterministic server list covering the free/paid/offline/
// city variants the resolver must distinguish (§9.2). Status 1 = online.
// Scores are set so ordering is deterministic (lower score = better).
func fixture() []api.LogicalServer {
	return []api.LogicalServer{
		{Name: "US#1", ExitCountry: "US", Tier: api.ServerTierPlus, Status: 1, Features: api.ServerFeatureP2P, City: "New York", Score: 1.0},
		{Name: "US#2", ExitCountry: "US", Tier: api.ServerTierFree, Status: 1, City: "New York", Score: 2.0},
		{Name: "US#3", ExitCountry: "US", Tier: api.ServerTierPlus, Status: 0, City: "New York", Score: 0.5},
		{Name: "DE#1", ExitCountry: "DE", Tier: api.ServerTierPlus, Status: 1, Features: api.ServerFeatureSecureCore, City: "Berlin", Score: 1.5},
		{Name: "DE-FREE#1", ExitCountry: "DE", Tier: api.ServerTierFree, Status: 1, City: "Berlin", Score: 3.0},
	}
}

func TestResolve_FastestFreeUser(t *testing.T) {
	s, err := Resolve(fixture(), config.ProfileConfig{Name: "Fast", Target: "fastest"}, api.ServerTierFree)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s == nil {
		t.Fatal("expected a server")
	}
	if !s.IsOnline() {
		t.Errorf("expected online server, got %q", s.Name)
	}
	if s.EffectiveTier() > api.ServerTierFree {
		t.Errorf("free user got paid server %q (tier %d)", s.Name, s.EffectiveTier())
	}
}

func TestResolve_CountryPlusUser(t *testing.T) {
	s, err := Resolve(fixture(), config.ProfileConfig{Name: "US", Target: "country:US"}, api.ServerTierPlus)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.Name != "US#1" {
		t.Errorf("want best US server US#1, got %q", s.Name)
	}
}

func TestResolve_CountryWithP2PFilter(t *testing.T) {
	s, err := Resolve(fixture(), config.ProfileConfig{Name: "US P2P", Target: "country:US", Filters: []string{"p2p"}}, api.ServerTierPlus)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.Name != "US#1" {
		t.Errorf("want only P2P US server US#1, got %q", s.Name)
	}
}

func TestResolve_CityCaseInsensitive(t *testing.T) {
	s, err := Resolve(fixture(), config.ProfileConfig{Name: "NYC", Target: "city:US/new york"}, api.ServerTierPlus)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.Name != "US#1" {
		t.Errorf("want US#1 via case-insensitive city match, got %q", s.Name)
	}
}

func TestResolve_CityNoMatchNotPaid(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "Nowhere", Target: "city:US/Nowhere"}, api.ServerTierPlus)
	if err == nil {
		t.Fatal("expected error for unknown city")
	}
	if errors.Is(err, ErrNeedsPaid) {
		t.Errorf("unknown city should not be a needs-paid error: %v", err)
	}
}

func TestResolve_ServerOffline(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "Off", Target: "server:US#3"}, api.ServerTierPlus)
	if err == nil {
		t.Fatal("expected error for offline server")
	}
	if !strings.Contains(err.Error(), "offline") {
		t.Errorf("want offline error, got %v", err)
	}
}

func TestResolve_ServerNeedsPaidForFreeUser(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "DE", Target: "server:DE#1"}, api.ServerTierFree)
	if err == nil {
		t.Fatal("expected error for above-tier server")
	}
	if !errors.Is(err, ErrNeedsPaid) {
		t.Errorf("want ErrNeedsPaid, got %v", err)
	}
}

func TestResolve_SecureCoreNeedsPaid(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "SC", Target: "country:DE", Filters: []string{"secure_core"}}, api.ServerTierFree)
	if err == nil {
		t.Fatal("expected error (only a paid server matches)")
	}
	if !errors.Is(err, ErrNeedsPaid) {
		t.Errorf("want ErrNeedsPaid (second pass matches ignoring tier), got %v", err)
	}
}

func TestResolve_TorNoMatchNotPaid(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "Tor", Target: "country:DE", Filters: []string{"tor"}}, api.ServerTierFree)
	if err == nil {
		t.Fatal("expected error (no Tor server exists)")
	}
	if errors.Is(err, ErrNeedsPaid) {
		t.Errorf("no matching server at all should not be needs-paid: %v", err)
	}
}

func TestResolve_ServerNotFound(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "Ghost", Target: "server:DOES-NOT-EXIST"}, api.ServerTierPlus)
	if err == nil {
		t.Fatal("expected not-found error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("want not-found error, got %v", err)
	}
}

func TestResolve_InvalidTarget(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "Bad", Target: "planet:mars"}, api.ServerTierPlus)
	if err == nil {
		t.Fatal("expected error for invalid target kind")
	}
	if errors.Is(err, ErrNeedsPaid) {
		t.Errorf("invalid target should not be needs-paid: %v", err)
	}
}

func TestResolve_ErrorNamesProfile(t *testing.T) {
	_, err := Resolve(fixture(), config.ProfileConfig{Name: "MyProfile", Target: "server:DOES-NOT-EXIST"}, api.ServerTierPlus)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "MyProfile") {
		t.Errorf("error should name the profile (§12), got %v", err)
	}
}
