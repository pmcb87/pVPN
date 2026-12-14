//go:build linux

package vpn

// ReapplyKillSwitchIfPersisted is a no-op on Linux: the systemd preboot
// unit (pvpn-preboot-killswitch.service) re-applies the kill switch at
// boot before any interface comes up. See preboot.go.
func ReapplyKillSwitchIfPersisted() {}

// ShutdownKillSwitch is a no-op on Linux: the kill switch is owned by the
// Connection and torn down by teardown()/Disconnect() on daemon stop, and the
// persisted boot policy is intentionally kept for the systemd preboot unit.
// Only macOS re-applies a Connection-less kill switch at start that needs an
// explicit shutdown clear.
func ShutdownKillSwitch() {}
