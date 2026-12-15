//go:build darwin

package network

import (
	"fmt"
	"net"
	"os/exec"
	"strings"
)

// tunnelV4 is the tunnel's own IPv4 address (vpn.DefaultVPNAddress without
// the /32 mask). It is kept local because the network package must not import
// the vpn package (import cycle).
const tunnelV4 = "10.2.0.2"

// scutilBackend installs Proton's in-tunnel DNS as the system's DEFAULT
// resolver via scutil's dynamic store (spec §8.3). On macOS there is no
// /etc/resolv.conf or D-Bus DNS stack to drive, so this is the only backend
// DetectBackend returns on darwin.
type scutilBackend struct{}

// Name returns a human-readable name for this backend.
func (b *scutilBackend) Name() string { return "scutil (dynamic store)" }

// SetDNS makes the tunnel resolver(s) the primary DNS by writing the pvpn
// IPv4 + DNS dictionaries into the dynamic store (OverridePrimary=1).
// ifIndex identifies the utun interface; its name is resolved and embedded
// in the scutil script so the keys bind to the live tunnel.
func (b *scutilBackend) SetDNS(ifIndex int, servers []net.IP) error {
	iface, err := net.InterfaceByIndex(ifIndex)
	if err != nil {
		return fmt.Errorf("resolve interface index %d: %w", ifIndex, err)
	}
	script := buildScutilSet(iface.Name, tunnelV4, servers)
	cmd := exec.Command("scutil")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("scutil set DNS: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// RevertDNS removes the pvpn dynamic-store keys, restoring the previous
// resolver (spec §8.3). It is idempotent: safe to call after a crash, since
// it merely removes keys that may already be gone.
func (b *scutilBackend) RevertDNS(ifIndex int) error {
	cmd := exec.Command("scutil")
	cmd.Stdin = strings.NewReader(buildScutilRemove())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("scutil revert DNS: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// scutilServiceIPv4 / scutilServiceDNS are the dynamic-store keys the pvpn
// service occupies. Making pvpn the primary service (OverridePrimary=1)
// with its own resolver makes the tunnel DNS the DEFAULT resolver rather
// than a scoped one (spec §8.3). The keys live in memory only and vanish
// on reboot or crash (spec D6), so there is no persisted state to restore.
const (
	scutilServiceIPv4 = "State:/Network/Service/pvpn/IPv4"
	scutilServiceDNS  = "State:/Network/Service/pvpn/DNS"
)

// buildScutilSet renders the script piped to `scutil` on stdin to install
// the pvpn IPv4 + DNS dictionaries. ifName is the utun interface, tunnelV4
// the tunnel's own address (10.2.0.2), dns the in-tunnel resolver(s).
func buildScutilSet(ifName, tunnelV4 string, dns []net.IP) string {
	addrs := make([]string, 0, len(dns))
	for _, ip := range dns {
		addrs = append(addrs, ip.String())
	}
	var b strings.Builder
	b.WriteString("open\n")
	b.WriteString("d.init\n")
	fmt.Fprintf(&b, "d.add Addresses * %s\n", tunnelV4)
	b.WriteString("d.add SubnetMasks * 255.255.255.255\n")
	b.WriteString("d.add Router 10.2.0.1\n")
	fmt.Fprintf(&b, "d.add InterfaceName %s\n", ifName)
	b.WriteString("d.add OverridePrimary # 1\n")
	fmt.Fprintf(&b, "set %s\n", scutilServiceIPv4)
	b.WriteString("d.init\n")
	fmt.Fprintf(&b, "d.add ServerAddresses * %s\n", strings.Join(addrs, " "))
	fmt.Fprintf(&b, "set %s\n", scutilServiceDNS)
	b.WriteString("quit\n")
	return b.String()
}

// buildScutilRemove renders the script that removes both pvpn keys,
// restoring the previous resolver (spec §8.3).
func buildScutilRemove() string {
	var b strings.Builder
	b.WriteString("open\n")
	fmt.Fprintf(&b, "remove %s\n", scutilServiceIPv4)
	fmt.Fprintf(&b, "remove %s\n", scutilServiceDNS)
	b.WriteString("quit\n")
	return b.String()
}
