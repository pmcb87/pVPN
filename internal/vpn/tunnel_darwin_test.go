//go:build darwin

package vpn

import (
	"errors"
	"testing"

	"github.com/YourDoritos/pvpn/internal/platform"
)

func TestDarwinStubsUnsupported(t *testing.T) {
	// NOTE (Task 7): the kill-switch half of this test was removed because the
	// macOS pf kill switch is now a real implementation (darwinKillSwitch), no
	// longer an ErrUnsupported stub. The tunnel half below stays until Task 10
	// replaces the tunnel stub.
	tun, err := newTunnel("wireguard", nil)
	if err != nil {
		t.Fatalf("newTunnel err = %v", err)
	}
	if err := tun.Up(&TunnelConfig{}); !errors.Is(err, platform.ErrUnsupported) {
		t.Fatalf("tun.Up = %v, want ErrUnsupported", err)
	}
}
