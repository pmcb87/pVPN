//go:build linux

package vpn

import (
	"fmt"

	"github.com/YourDoritos/pvpn/internal/stealth"
)

// wgTunnel adapts *WireGuardManager to Tunnel.
type wgTunnel struct{ m *WireGuardManager }

func (t *wgTunnel) Up(cfg *TunnelConfig) error {
	return t.m.Up(&WireGuardConfig{
		PrivateKey: cfg.PrivateKey,
		PublicKey:  cfg.PublicKey,
		Endpoint:   cfg.Endpoint,
		Address:    cfg.Address,
	})
}
func (t *wgTunnel) Down() error                { return t.m.Down() }
func (t *wgTunnel) Close() error               { return t.m.Close() }
func (t *wgTunnel) Stats() (*PeerStats, error) { return t.m.Stats() }
func (t *wgTunnel) InterfaceName() string      { return t.m.InterfaceName() }
func (t *wgTunnel) IfIndex() int               { return t.m.IfIndex() }

// stealthTunnel adapts *stealth.StealthManager to Tunnel, translating Stats().
type stealthTunnel struct{ m *stealth.StealthManager }

func (t *stealthTunnel) Up(cfg *TunnelConfig) error {
	return t.m.Up(&stealth.StealthConfig{
		PrivateKey: cfg.PrivateKey,
		PublicKey:  cfg.PublicKey,
		ServerIP:   cfg.ServerIP,
		Port:       cfg.Port,
		SNI:        cfg.SNI,
		Address:    cfg.Address,
	})
}
func (t *stealthTunnel) Down() error  { return t.m.Down() }
func (t *stealthTunnel) Close() error { return t.m.Close() }
func (t *stealthTunnel) Stats() (*PeerStats, error) {
	rx, tx, hs, err := t.m.Stats()
	if err != nil {
		return nil, err
	}
	return &PeerStats{RxBytes: rx, TxBytes: tx, LastHandshake: hs}, nil
}
func (t *stealthTunnel) InterfaceName() string { return t.m.InterfaceName() }
func (t *stealthTunnel) IfIndex() int          { return t.m.IfIndex() }

func newTunnel(protocol string, onLog func(string)) (Tunnel, error) {
	if protocol == "stealth" {
		sm := stealth.NewStealthManager()
		sm.OnLog = onLog
		return &stealthTunnel{m: sm}, nil
	}
	m, err := NewWireGuardManager()
	if err != nil {
		return nil, fmt.Errorf("create wireguard manager: %w", err)
	}
	return &wgTunnel{m: m}, nil
}

var (
	_ Tunnel = (*wgTunnel)(nil)
	_ Tunnel = (*stealthTunnel)(nil)
)
