package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/profile"
)

// profileFixture is a deterministic server list covering the free/paid/city
// variants the profile resolver must distinguish. Status 1 = online; lower
// Score = better.
func profileFixture() []api.LogicalServer {
	return []api.LogicalServer{
		{Name: "US#1", ExitCountry: "US", Tier: api.ServerTierPlus, Status: 1, Features: api.ServerFeatureP2P, City: "New York", Score: 1.0},
		{Name: "US#2", ExitCountry: "US", Tier: api.ServerTierFree, Status: 1, City: "New York", Score: 2.0},
		{Name: "DE#1", ExitCountry: "DE", Tier: api.ServerTierPlus, Status: 1, City: "Berlin", Score: 1.5},
	}
}

// newProfileDaemon builds a daemon with a fixture server list and an explicit
// user tier, without touching disk. cfg globals are pinned so inheritance
// assertions are OS-independent.
func newProfileDaemon(profiles []config.ProfileConfig, tier int) *Daemon {
	cfg := config.DefaultConfig()
	cfg.Connection.Protocol = "smart"
	cfg.Connection.Mode = "tunnel"
	cfg.Profiles = profiles
	d := New(cfg, api.NewClient(nil), nil)
	d.serverList = profileFixture()
	d.vpnInfo = &api.VPNInfoResponse{VPN: api.VPNInfo{MaxTier: tier}}
	return d
}

func TestResolveProfileConnect(t *testing.T) {
	ns := 2
	pf := true
	ks := false
	profiles := []config.ProfileConfig{
		{
			Name: "US P2P", Target: "country:US", Filters: []string{"p2p"},
			Protocol: "wireguard", Mode: "proxy",
			Netshield: &ns, PortForwarding: &pf, Killswitch: &ks,
		},
	}
	d := newProfileDaemon(profiles, api.ServerTierPlus)

	// Case-insensitive lookup resolves to the expected server + overrides.
	server, protocol, mode, ov, err := d.resolveProfileConnect("us p2p", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if server == nil || server.Name != "US#1" {
		t.Fatalf("resolved server = %v, want US#1", server)
	}
	if protocol != "wireguard" {
		t.Errorf("protocol = %q, want wireguard (profile override)", protocol)
	}
	if mode != "proxy" {
		t.Errorf("mode = %q, want proxy (profile override)", mode)
	}
	if ov == nil {
		t.Fatal("expected a non-nil override")
	}
	if ov.protocol != "wireguard" || ov.mode != "proxy" {
		t.Errorf("ov protocol/mode = %q/%q, want wireguard/proxy", ov.protocol, ov.mode)
	}
	if ov.netshield == nil || *ov.netshield != 2 {
		t.Errorf("ov.netshield = %v, want 2", ov.netshield)
	}
	if ov.portFwd == nil || !*ov.portFwd {
		t.Errorf("ov.portFwd = %v, want true", ov.portFwd)
	}
	if ov.killSw == nil || *ov.killSw {
		t.Errorf("ov.killSw = %v, want false", ov.killSw)
	}

	// Unknown profile name lists available names.
	_, _, _, _, err = d.resolveProfileConnect("nope", "")
	if err == nil || !strings.Contains(err.Error(), "unknown profile") || !strings.Contains(err.Error(), "US P2P") {
		t.Errorf("unknown-profile error = %v, want it to name available profiles", err)
	}
}

func TestResolveProfileConnect_Inherits(t *testing.T) {
	d := newProfileDaemon([]config.ProfileConfig{{Name: "Plain", Target: "country:DE"}}, api.ServerTierPlus)
	d.cfg.Connection.Protocol = "stealth"
	d.cfg.Connection.Mode = "tunnel"

	// Profile omits protocol+mode: protocol inherits config; request --mode
	// wins over config when the profile sets no mode.
	_, protocol, mode, ov, err := d.resolveProfileConnect("Plain", "proxy")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if protocol != "stealth" {
		t.Errorf("protocol = %q, want stealth (inherited from config)", protocol)
	}
	if mode != "proxy" {
		t.Errorf("mode = %q, want proxy (request --mode, profile omits)", mode)
	}
	if ov == nil {
		t.Fatal("expected a non-nil override")
	}
	if ov.protocol != "" || ov.mode != "" || ov.netshield != nil || ov.portFwd != nil || ov.killSw != nil {
		t.Errorf("omitted profile fields must produce an empty/nil override: %+v", ov)
	}
}

// A free user requesting a profile that only matches paid servers must get the
// resolver's ErrNeedsPaid verbatim (so §12 messaging is preserved).
func TestResolveProfileConnect_NeedsPaidPassthrough(t *testing.T) {
	d := newProfileDaemon([]config.ProfileConfig{{Name: "DE", Target: "server:DE#1"}}, api.ServerTierFree)
	_, _, _, _, err := d.resolveProfileConnect("DE", "")
	if !errors.Is(err, profile.ErrNeedsPaid) {
		t.Fatalf("err = %v, want wrapped profile.ErrNeedsPaid", err)
	}
}

func TestApplyOverride(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(nil), nil)
	d.cfg.Features.NetShield = 1
	d.cfg.Features.VPNAccelerator = true
	d.cfg.Features.ModerateNAT = false
	d.cfg.Features.PortForwarding = false
	d.cfg.Connection.KillSwitch = true

	want := api.CertificateFeatures{
		NetShieldLevel: 1, SplitTCP: true, RandomNAT: true, PortForwarding: false,
	}

	// ov == nil => byte-identical to the pure-cfg result (zero-regression guard).
	cf0, ks0 := d.effectiveFeatures("tunnel", nil)
	if cf0 != want {
		t.Errorf("no-override cert features = %+v, want %+v", cf0, want)
	}
	if !ks0 {
		t.Errorf("no-override killswitch = %v, want true (cfg value)", ks0)
	}

	// ov.netshield set => only NetShield changes.
	ns := 2
	cf1, ks1 := d.effectiveFeatures("tunnel", &featureOverride{netshield: &ns})
	if cf1.NetShieldLevel != 2 {
		t.Errorf("netshield override = %d, want 2", cf1.NetShieldLevel)
	}
	if cf1.SplitTCP != want.SplitTCP || cf1.RandomNAT != want.RandomNAT || cf1.PortForwarding != want.PortForwarding {
		t.Errorf("netshield override changed unrelated fields: %+v", cf1)
	}
	if !ks1 {
		t.Errorf("netshield override touched killswitch: %v", ks1)
	}

	// ov.killSw=false forces the kill switch off.
	off := false
	_, ks2 := d.effectiveFeatures("tunnel", &featureOverride{killSw: &off})
	if ks2 {
		t.Errorf("killSw=false override => killswitch %v, want false", ks2)
	}

	// Proxy mode: kill switch always off regardless of the override.
	on := true
	_, ks3 := d.effectiveFeatures("proxy", &featureOverride{killSw: &on})
	if ks3 {
		t.Errorf("proxy-mode killswitch = %v, want false regardless of override", ks3)
	}
	_, ks4 := d.effectiveFeatures("proxy", nil)
	if ks4 {
		t.Errorf("proxy-mode killswitch (nil ov) = %v, want false", ks4)
	}
}

func TestStatusIncludesStats(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(nil), nil)

	// Seed the rate tracker: +2000 rx / +600 tx over 2 s => 1000/300 B/s.
	base := time.Unix(1_000_000, 0)
	d.rates.Add(0, 0, base)
	d.rates.Add(2000, 600, base.Add(2*time.Second))
	d.latencyMS = 55

	// Proxy mode: ExitIP + ProxyActive populated.
	px := ipc.StatusData{Mode: "proxy"}
	d.fillLiveStats(&px, "203.0.113.9", 7)
	if px.RxRate != 1000 || px.TxRate != 300 {
		t.Errorf("rates = (%d,%d), want (1000,300)", px.RxRate, px.TxRate)
	}
	if px.LatencyMS != 55 {
		t.Errorf("latency = %d, want 55 (stored field)", px.LatencyMS)
	}
	if px.ExitIP != "203.0.113.9" {
		t.Errorf("exit IP = %q, want 203.0.113.9", px.ExitIP)
	}
	if px.ProxyActive != 7 {
		t.Errorf("proxy active = %d, want 7", px.ProxyActive)
	}

	// Tunnel mode: ProxyActive stays 0 even if a count is passed.
	tn := ipc.StatusData{Mode: "tunnel"}
	d.fillLiveStats(&tn, "198.51.100.1", 7)
	if tn.ProxyActive != 0 {
		t.Errorf("tunnel proxy active = %d, want 0", tn.ProxyActive)
	}
	if tn.ExitIP != "198.51.100.1" || tn.LatencyMS != 55 {
		t.Errorf("tunnel live stats = %+v", tn)
	}
}
