//go:build darwin

package network

import (
	"net"
	"strings"
	"testing"
)

func TestBuildScutilSet(t *testing.T) {
	s := buildScutilSet("utun4", "10.2.0.2", []net.IP{net.ParseIP("10.2.0.1")})
	for _, want := range []string{
		"d.add Addresses * 10.2.0.2",
		"d.add SubnetMasks * 255.255.255.255",
		"d.add Router 10.2.0.1",
		"d.add InterfaceName utun4",
		"d.add OverridePrimary # 1",
		"set State:/Network/Service/pvpn/IPv4",
		"d.add ServerAddresses * 10.2.0.1",
		"set State:/Network/Service/pvpn/DNS",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("scutil set script missing %q:\n%s", want, s)
		}
	}
}

func TestBuildScutilSet_MultipleDNS(t *testing.T) {
	s := buildScutilSet("utun4", "10.2.0.2",
		[]net.IP{net.ParseIP("10.2.0.1"), net.ParseIP("9.9.9.9")})
	if !strings.Contains(s, "d.add ServerAddresses * 10.2.0.1 9.9.9.9") {
		t.Errorf("multiple DNS servers must be space-joined:\n%s", s)
	}
}

func TestBuildScutilRemove(t *testing.T) {
	s := buildScutilRemove()
	for _, want := range []string{
		"remove State:/Network/Service/pvpn/IPv4",
		"remove State:/Network/Service/pvpn/DNS",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("scutil remove script missing %q:\n%s", want, s)
		}
	}
}
