//go:build darwin

package vpn

// M2: implement macOS teardown (remove pvpn routes, scutil keys, flush
// the pf anchor when killswitch.state is absent).
func ForceCleanup()      {}
func CleanupIfNoTunnel() {}
