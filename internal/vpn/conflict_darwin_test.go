//go:build darwin

package vpn

import "testing"

func TestClassifyConflict(t *testing.T) {
	// A foreign utun carrying a split-default -> conflict.
	rs := []routeView{
		{ifName: "utun9", dstZero: true, prefixLen: 1},
	}
	if got := classifyConflict(rs, "utun4"); got != "utun9" {
		t.Errorf("classifyConflict = %q, want utun9", got)
	}
	// Our own utun does not count.
	rs = []routeView{{ifName: "utun4", dstZero: true, prefixLen: 0}}
	if got := classifyConflict(rs, "utun4"); got != "" {
		t.Errorf("own utun must not conflict, got %q", got)
	}
	// A physical default route does not count (only utun* VPNs do).
	rs = []routeView{{ifName: "en0", dstZero: true, prefixLen: 0}}
	if got := classifyConflict(rs, "utun4"); got != "" {
		t.Errorf("physical default must not conflict, got %q", got)
	}
	// A foreign utun host route (not default-covering) does not count.
	rs = []routeView{{ifName: "utun9", dstZero: false, prefixLen: 32}}
	if got := classifyConflict(rs, "utun4"); got != "" {
		t.Errorf("non-default utun route must not conflict, got %q", got)
	}
}
