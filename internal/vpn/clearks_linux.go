//go:build linux

package vpn

import "os/exec"

// clearLeftoverKillSwitch removes any stale runtime/pre-boot kill switch so a
// fresh handshake can dial out.
func clearLeftoverKillSwitch() {
	// Kill switch not requested but preboot table may still exist.
	// Tear it down so the handshake can dial out. Matches the
	// cleanup path in ClearPrebootKillSwitch.
	exec.Command("nft", "delete", "table", "inet", tableName).Run()
	_ = ClearPrebootKillSwitch()
}
