//go:build darwin

package vpn

import (
	"net"
	"strings"
	"testing"
)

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
