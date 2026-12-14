//go:build linux

package vpn

// ReapplyKillSwitchIfPersisted is a no-op on Linux: the systemd preboot
// unit (pvpn-preboot-killswitch.service) re-applies the kill switch at
// boot before any interface comes up. See preboot.go.
func ReapplyKillSwitchIfPersisted() {}
