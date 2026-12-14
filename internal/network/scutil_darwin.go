//go:build darwin

package network

import (
	"fmt"
	"net"
	"strings"
)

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
