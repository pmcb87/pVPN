//go:build darwin

package vpn

import (
	"os"
	"testing"
)

// TestShouldFlushPFAnchor_FailClosed pins the spec §8.6 / D11 fail-closed rule:
// ForceCleanup may flush the pf kill-switch anchor ONLY when the kill-switch
// marker is ABSENT. With the marker present the rules must stay up, so the
// flush must be refused. redirectKSPaths (preboot_darwin_test.go) points
// ksMarkerPath at a temp dir so this touches no real state and no pf.
func TestShouldFlushPFAnchor_FailClosed(t *testing.T) {
	redirectKSPaths(t)

	// Marker absent -> safe to flush (kill switch was off / not persisted).
	if !shouldFlushPFAnchor() {
		t.Fatal("marker absent: shouldFlushPFAnchor() = false, want true (anchor may be flushed)")
	}

	// Marker present -> must NOT flush (fail closed: pf rules stay up).
	f, err := os.Create(ksMarkerPath)
	if err != nil {
		t.Fatalf("create marker: %v", err)
	}
	f.Close()
	if shouldFlushPFAnchor() {
		t.Fatal("marker present: shouldFlushPFAnchor() = true, want false (fail closed — rules must stay)")
	}
}
