//go:build darwin

package vpn

import "net"

// M2: macOS has no pre-boot kill switch (no systemd pre-boot unit).
func WritePrebootKillSwitch(serverIP net.IP, apiIPs []net.IP) error { return nil }
func ClearPrebootKillSwitch() error                                 { return nil }
func LoadPinnedAPIIPs() []string                                    { return nil }
