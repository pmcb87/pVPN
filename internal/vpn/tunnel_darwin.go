//go:build darwin

package vpn

import "github.com/YourDoritos/pvpn/internal/platform"

// M1: replace with the netstack tunnel for proxy mode, and the utun tunnel (M2).
type darwinTunnel struct{}

func (darwinTunnel) Up(cfg *TunnelConfig) error { return platform.ErrUnsupported }
func (darwinTunnel) Down() error                { return nil }
func (darwinTunnel) Close() error               { return nil }
func (darwinTunnel) Stats() (*PeerStats, error) { return nil, platform.ErrUnsupported }
func (darwinTunnel) InterfaceName() string      { return "" }
func (darwinTunnel) IfIndex() int               { return 0 }

func newTunnel(protocol string, onLog func(string)) (Tunnel, error) { return darwinTunnel{}, nil }

var _ Tunnel = darwinTunnel{}
