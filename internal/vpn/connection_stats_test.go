package vpn

import "testing"

// TestConnectionInfoExitIP verifies the ExitIP field round-trips through
// Info(). ExitIP is populated at connect time from the connected server's
// listed exit IP in both the tunnel and proxy connect paths.
func TestConnectionInfoExitIP(t *testing.T) {
	c := NewConnection(nil, nil)
	c.mu.Lock()
	c.info.ExitIP = "203.0.113.9"
	c.mu.Unlock()

	if got := c.Info().ExitIP; got != "203.0.113.9" {
		t.Errorf("Info().ExitIP = %q, want %q", got, "203.0.113.9")
	}
}

// TestProxyActiveConnsZeroWhenNoProxy verifies ProxyActiveConns reports 0
// when no proxy server is active (tunnel mode, or not connected).
func TestProxyActiveConnsZeroWhenNoProxy(t *testing.T) {
	c := NewConnection(nil, nil)
	if c.proxy != nil {
		t.Fatal("precondition: expected c.proxy to be nil on a fresh Connection")
	}
	if got := c.ProxyActiveConns(); got != 0 {
		t.Errorf("ProxyActiveConns() = %d, want 0 when no proxy server", got)
	}
}

// TestLatencyNetNilInTunnelMode verifies LatencyNet returns nil when there is
// no proxy tunnel (tunnel mode uses the host resolver, not a netstack handle).
func TestLatencyNetNilInTunnelMode(t *testing.T) {
	c := NewConnection(nil, nil)
	if c.proxyTun != nil {
		t.Fatal("precondition: expected c.proxyTun to be nil on a fresh Connection")
	}
	if got := c.LatencyNet(); got != nil {
		t.Errorf("LatencyNet() = %v, want nil in tunnel mode", got)
	}
}
