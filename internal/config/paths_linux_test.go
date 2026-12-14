//go:build linux

package config

import "testing"

func TestLinuxPaths(t *testing.T) {
	if got := ConfigDir(); got != "/etc/pvpn" {
		t.Fatalf("ConfigDir = %q, want /etc/pvpn", got)
	}
	if got := DataDir(); got != "/var/lib/pvpn" {
		t.Fatalf("DataDir = %q, want /var/lib/pvpn", got)
	}
}
