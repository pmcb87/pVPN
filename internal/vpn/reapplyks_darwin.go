//go:build darwin

package vpn

import (
	"log"
	"net"
)

// ReapplyKillSwitchIfPersisted re-applies the pf kill switch at daemon
// start if the macOS marker is present (spec §8.4, D11). macOS has no
// early-boot unit, so pvpnd itself restores the fail-closed policy using
// the pinned API IPs. The tunnel interface is not up yet, so rules render
// with tunnelIf = "" (KillSwitch.Enable re-renders once connected).
func ReapplyKillSwitchIfPersisted() {
	if !killSwitchMarkerExists() {
		return
	}
	var apiIPs []net.IP
	for _, s := range LoadPinnedAPIIPs() {
		if ip := net.ParseIP(s); ip != nil {
			apiIPs = append(apiIPs, ip)
		}
	}
	ks, err := newKillSwitch()
	if err != nil {
		log.Printf("kill switch: re-apply at start failed to construct: %v", err)
		return
	}
	// serverIP is unknown until the next connect; pass nil (the server pass
	// line is simply omitted — reconnect's step-0 Enable adds the real one).
	if err := ks.Enable(nil, apiIPs); err != nil {
		log.Printf("kill switch: re-apply at start failed: %v", err)
	}
}
