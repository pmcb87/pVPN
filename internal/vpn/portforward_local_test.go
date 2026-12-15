package vpn

import "testing"

// TestPortForwardLocalStatus_NilRelay guards the nil path: a connection with no
// relay (tunnel mode, or no port forwarding) reports "". The relaying behaviour
// itself is covered by the hermetic E2E.
func TestPortForwardLocalStatus_NilRelay(t *testing.T) {
	c := &Connection{}
	if s := c.PortForwardLocalStatus(); s != "" {
		t.Fatalf("PortForwardLocalStatus() = %q, want \"\"", s)
	}
}
