package vpn

import (
	"net"
	"time"
)

// DefaultVPNAddress is the default internal VPN address assigned by Proton.
const DefaultVPNAddress = "10.2.0.2/32"

// PeerStats holds WireGuard peer statistics.
type PeerStats struct {
	RxBytes       int64
	TxBytes       int64
	LastHandshake time.Time
}

// TunnelConfig is the OS-neutral superset used to bring up any tunnel.
type TunnelConfig struct {
	PrivateKey string
	PublicKey  string
	Address    string
	Endpoint   string   // "ip:port" for kernel/netstack WireGuard
	ServerIP   string   // entry IP (stealth)
	Port       int      // stealth TCP port
	SNI        string   // stealth TLS SNI
	Protocol   string   // "wireguard" | "stealth"
	MTU        int      // 0 = per-protocol default (1420 WireGuard, stealth.DefaultMTU for stealth)
	DNS        []string // in-tunnel resolver(s); default ["10.2.0.1"]
}

// Tunnel is an OS-specific tunnel implementation.
type Tunnel interface {
	Up(cfg *TunnelConfig) error
	Down() error
	Close() error
	Stats() (*PeerStats, error)
	InterfaceName() string
	IfIndex() int
}

// Router manages OS routing for the tunnel.
type Router interface {
	Up(tunnelIf string, serverIP net.IP) error
	Down() error
	RefreshLAN()
}

// KillSwitch matches the existing concrete method set.
type KillSwitch interface {
	Enable(serverIP net.IP, apiIPs []net.IP) error
	Disable() error
	IsEnabled() bool
	RefreshAPIIPs(ips []net.IP) error
}
