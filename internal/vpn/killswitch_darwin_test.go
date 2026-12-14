//go:build darwin

package vpn

import (
	"net"
	"strings"
	"testing"
)

// darwinKillSwitch must keep satisfying the interface doConnect type-asserts to
// install the tunnel-interface pass once the utun is up. If this method is ever
// renamed or its signature changed, the assertion in doConnect would silently
// become a no-op and in-tunnel traffic would be dropped by the kill switch —
// this compile-time guard fails the build instead.
var _ interface {
	SetTunnelInterface(string) error
} = (*darwinKillSwitch)(nil)

func TestSetTunnelInterface_NoopWhenDisabled(t *testing.T) {
	ks := &darwinKillSwitch{}
	if err := ks.SetTunnelInterface("utun9"); err != nil {
		t.Fatalf("SetTunnelInterface on a disabled kill switch: %v", err)
	}
	if ks.tunnelIf != "utun9" {
		t.Fatalf("tunnelIf = %q, want utun9", ks.tunnelIf)
	}
	if ks.enabled {
		t.Fatal("kill switch must stay disabled (no pfctl exec on the disabled path)")
	}
}

func TestBuildPFRules_ContainsServerIP(t *testing.T) {
	r := buildPFRules(net.ParseIP("203.0.113.42"), nil, "utun4")
	if !strings.Contains(r, "to 203.0.113.42") {
		t.Errorf("ruleset does not pass to server IP:\n%s", r)
	}
}

func TestBuildPFRules_AllowsLoopbackAndTunnel(t *testing.T) {
	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
	if !strings.Contains(r, "pass out quick on lo0 all") {
		t.Errorf("missing lo0 pass:\n%s", r)
	}
	if !strings.Contains(r, "pass out quick on utun4 all") {
		t.Errorf("missing tunnel pass:\n%s", r)
	}
}

func TestBuildPFRules_OmitsTunnelWhenUnknown(t *testing.T) {
	// Step 0 of the connect flow applies the kill switch BEFORE the utun
	// exists; referencing an absent interface in `on <if>` makes pfctl
	// error "unknown interface", so the tunnel pass is omitted until the
	// name is known (spec §6.2 two-phase Enable).
	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "")
	if strings.Contains(r, " on utun") {
		t.Errorf("tunnel pass must be absent when tunnelIf is empty:\n%s", r)
	}
}

func TestBuildPFRules_NilServerIP(t *testing.T) {
	// The daemon-start re-apply (reapplyks_darwin.go) passes a nil serverIP
	// because the server is unknown until the next connect. serverIP.To4()
	// on a nil net.IP returns nil, so the server pass line is simply omitted
	// — the ruleset must still render (loopback + API IPs + terminal block)
	// rather than panic.
	ips := []net.IP{net.ParseIP("185.159.159.148")}
	r := buildPFRules(nil, ips, "")
	if strings.Contains(r, "pass out quick inet from any to <nil>") {
		t.Errorf("nil serverIP must not render a <nil> pass line:\n%s", r)
	}
	if !strings.Contains(r, "pass out quick on lo0 all") {
		t.Errorf("ruleset should still render with a nil serverIP:\n%s", r)
	}
	if !strings.Contains(r, "to 185.159.159.148") {
		t.Errorf("pinned API IP pass should still render with a nil serverIP:\n%s", r)
	}
	if !strings.Contains(r, "block drop out quick all") {
		t.Errorf("terminal block should still render with a nil serverIP:\n%s", r)
	}
}

func TestBuildPFRules_AllowsAPIIPs(t *testing.T) {
	ips := []net.IP{net.ParseIP("185.159.159.148"), net.ParseIP("185.159.158.10")}
	r := buildPFRules(net.ParseIP("1.2.3.4"), ips, "utun4")
	for _, ip := range ips {
		if !strings.Contains(r, "to "+ip.String()) {
			t.Errorf("missing pinned API IP %s:\n%s", ip, r)
		}
	}
}

func TestBuildPFRules_AllowsRFC1918(t *testing.T) {
	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
	for _, c := range []string{"to 10.0.0.0/8", "to 172.16.0.0/12", "to 192.168.0.0/16"} {
		if !strings.Contains(r, c) {
			t.Errorf("missing LAN rule %q:\n%s", c, r)
		}
	}
}

func TestBuildPFRules_AllowsDHCP(t *testing.T) {
	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
	if !strings.Contains(r, "proto udp from any to any port { 67, 68 }") {
		t.Errorf("missing DHCPv4:\n%s", r)
	}
	if !strings.Contains(r, "fe80::/10 port { 546, 547 }") {
		t.Errorf("missing DHCPv6:\n%s", r)
	}
}

func TestBuildPFRules_TerminalBlock(t *testing.T) {
	r := buildPFRules(net.ParseIP("1.2.3.4"), nil, "utun4")
	if !strings.Contains(r, "block drop out quick all") {
		t.Errorf("missing terminal block:\n%s", r)
	}
	// F-2 guard: no broad established/keep-state exemption.
	if strings.Contains(r, "keep state") || strings.Contains(r, "established") {
		t.Errorf("ruleset must have no established/keep-state exemption (F-2):\n%s", r)
	}
}

func TestParsePFToken(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want string
	}{
		{"typical", "pf enabled\nToken : 4751133548388871926\n", "4751133548388871926"},
		{"extra_spaces", "  Token :   12345  \n", "12345"},
		{"no_token", "pf already enabled\n", ""},
		{"empty", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parsePFToken(c.out); got != c.want {
				t.Errorf("parsePFToken(%q) = %q, want %q", c.out, got, c.want)
			}
		})
	}
}

func TestUnionIPv4(t *testing.T) {
	ip := func(s string) net.IP { return net.ParseIP(s) }

	// Dedup across a and b, preserve a's order first, drop non-IPv4.
	a := []net.IP{ip("1.1.1.1"), ip("2.2.2.2"), ip("2001:db8::1")}
	b := []net.IP{ip("2.2.2.2"), ip("3.3.3.3"), ip("::1")}
	got := unionIPv4(a, b)
	want := []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"}
	if len(got) != len(want) {
		t.Fatalf("unionIPv4 len = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i, w := range want {
		if got[i].String() != w {
			t.Errorf("unionIPv4[%d] = %s, want %s (full: %v)", i, got[i], w, got)
		}
	}

	if out := unionIPv4(nil, nil); len(out) != 0 {
		t.Errorf("unionIPv4(nil, nil) = %v, want empty", out)
	}
}

func TestBuildPFRules_StableAcrossServerIPs(t *testing.T) {
	strip := func(s, ip string) string {
		var out []string
		for _, l := range strings.Split(s, "\n") {
			if strings.Contains(l, "to "+ip) {
				continue
			}
			out = append(out, l)
		}
		return strings.Join(out, "\n")
	}
	a := buildPFRules(net.ParseIP("10.11.12.13"), nil, "utun4")
	b := buildPFRules(net.ParseIP("203.0.113.254"), nil, "utun4")
	if strip(a, "10.11.12.13") != strip(b, "203.0.113.254") {
		t.Error("ruleset structure must differ only in the server-IP line")
	}
}
