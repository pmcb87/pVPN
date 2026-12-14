//go:build darwin

package vpn

import (
	"net"

	"github.com/YourDoritos/pvpn/internal/platform"
)

// M2: implement the macOS router.
type darwinRouter struct{}

func (darwinRouter) Up(tunnelIf string, serverIP net.IP) error { return platform.ErrUnsupported }
func (darwinRouter) Down() error                               { return nil }
func (darwinRouter) RefreshLAN()                               {}

func newRouter(onLog func(string)) Router { return darwinRouter{} }

var _ Router = darwinRouter{}
