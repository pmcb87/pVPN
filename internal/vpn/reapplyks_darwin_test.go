//go:build darwin

package vpn

import "testing"

// With no marker present the re-apply must return before constructing the
// kill switch or shelling out to pfctl. This is the host-testable decision
// branch; the marker-present path invokes pfctl and is device-gated (G3).
func TestReapplyKillSwitchIfPersisted_NoMarkerIsNoOp(t *testing.T) {
	redirectKSPaths(t) // temp dir with no killswitch.state
	if killSwitchMarkerExists() {
		t.Fatal("precondition: no marker should exist in a fresh temp dir")
	}
	// Must not panic and must not reach pfctl (returns early on absent marker).
	ReapplyKillSwitchIfPersisted()
}
