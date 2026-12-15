//go:build darwin

package vpn

import (
	"fmt"
	"os/exec"
	"strings"
)

// newKillSwitch constructs the macOS pf kill switch. pfctl ships with every
// macOS, but LookPath keeps the failure legible on a stripped-down system and
// mirrors the Linux `nft` availability check. The returned kill switch is
// fresh and disabled.
func newKillSwitch() (KillSwitch, error) {
	if _, err := exec.LookPath("pfctl"); err != nil {
		return nil, fmt.Errorf("pfctl not found: %w (is this macOS?)", err)
	}
	return &darwinKillSwitch{}, nil
}

// VerifyKillSwitch asserts the pf kill-switch ruleset is actually loaded in
// our anchor. The daemon calls this after every successful connect when the
// user has the kill switch enabled (daemon.go F-11 guard); a missing terminal
// block rule there means daemon state and kernel state disagree, so the safe
// action is to fail loudly rather than leave the user unprotected. Mirrors the
// Linux VerifyKillSwitch guard.
func VerifyKillSwitch() error {
	out, err := exec.Command("pfctl", "-a", pfAnchor, "-sr").CombinedOutput()
	if err != nil {
		return fmt.Errorf("pf kill switch anchor %q not loaded: %w: %s", pfAnchor, err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "block drop out quick all") {
		return fmt.Errorf("pf kill switch anchor %q missing terminal block rule (unprotected): %s", pfAnchor, strings.TrimSpace(string(out)))
	}
	return nil
}

// clearLeftoverKillSwitch removes any stale kill-switch anchor and preboot
// marker so a fresh handshake can dial out when the user has NOT requested a
// kill switch. Best-effort; mirrors clearLeftoverKillSwitch on Linux.
func clearLeftoverKillSwitch() {
	exec.Command("pfctl", "-a", pfAnchor, "-F", "all").Run()
	_ = ClearPrebootKillSwitch()
}
