//go:build darwin

package vpn

import (
	"net"

	"github.com/YourDoritos/pvpn/internal/platform"
)

type darwinKillSwitch struct{}

func (darwinKillSwitch) Enable(serverIP net.IP, apiIPs []net.IP) error {
	return platform.ErrUnsupported
}
func (darwinKillSwitch) Disable() error                   { return nil }
func (darwinKillSwitch) IsEnabled() bool                  { return false }
func (darwinKillSwitch) RefreshAPIIPs(ips []net.IP) error { return nil }

// M2: real pf kill switch.
func newKillSwitch() (KillSwitch, error) { return darwinKillSwitch{}, nil }

// VerifyKillSwitch is the darwin half of the free function the daemon calls.
func VerifyKillSwitch() error { return nil }

// clearLeftoverKillSwitch: nothing to clear on macOS yet (M2).
func clearLeftoverKillSwitch() {}

var _ KillSwitch = darwinKillSwitch{}
