//go:build linux

package vpn

import "testing"

// On Linux the function is a compiled no-op: the systemd preboot unit owns
// boot-time re-apply. This asserts the shared call is safe to invoke (it
// must never panic or touch kernel state here).
func TestReapplyKillSwitchIfPersisted_LinuxNoOp(t *testing.T) {
	ReapplyKillSwitchIfPersisted()
}
