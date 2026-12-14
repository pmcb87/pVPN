//go:build darwin

package vpn

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func redirectKSPaths(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	oldM, oldA := ksMarkerPath, ksAPIIPsPath
	ksMarkerPath = filepath.Join(dir, "killswitch.state")
	ksAPIIPsPath = filepath.Join(dir, "api-ips.txt")
	t.Cleanup(func() { ksMarkerPath, ksAPIIPsPath = oldM, oldA })
}

func TestDarwinKSPersistence_RoundTrip(t *testing.T) {
	redirectKSPaths(t)
	ips := []net.IP{net.ParseIP("185.159.159.148"), net.ParseIP("185.159.158.10")}
	if err := WritePrebootKillSwitch(net.ParseIP("1.2.3.4"), ips); err != nil {
		t.Fatalf("write: %v", err)
	}
	if !killSwitchMarkerExists() {
		t.Fatal("marker should exist after write")
	}
	got := LoadPinnedAPIIPs()
	if len(got) != 2 || got[0] != "185.159.159.148" {
		t.Fatalf("LoadPinnedAPIIPs = %v, want the two IPs", got)
	}
	if err := ClearPrebootKillSwitch(); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if killSwitchMarkerExists() {
		t.Fatal("marker should be gone after clear")
	}
}

func TestDarwinKSPersistence_LoadMissingIsEmpty(t *testing.T) {
	redirectKSPaths(t)
	if got := LoadPinnedAPIIPs(); len(got) != 0 {
		t.Fatalf("LoadPinnedAPIIPs on fresh dir = %v, want empty", got)
	}
	if _, err := os.Stat(ksAPIIPsPath); !os.IsNotExist(err) {
		t.Fatal("no api-ips file should exist yet")
	}
}
