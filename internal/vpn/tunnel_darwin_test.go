//go:build darwin

package vpn

import (
	"errors"
	"net"
	"testing"

	"github.com/YourDoritos/pvpn/internal/platform"
)

func TestDarwinStubsUnsupported(t *testing.T) {
	ks, _ := newKillSwitch()
	if err := ks.Enable(net.IPv4(1, 2, 3, 4), nil); !errors.Is(err, platform.ErrUnsupported) {
		t.Fatalf("killswitch.Enable = %v, want ErrUnsupported", err)
	}
	tun, err := newTunnel("wireguard", nil)
	if err != nil {
		t.Fatalf("newTunnel err = %v", err)
	}
	if err := tun.Up(&TunnelConfig{}); !errors.Is(err, platform.ErrUnsupported) {
		t.Fatalf("tun.Up = %v, want ErrUnsupported", err)
	}
}
