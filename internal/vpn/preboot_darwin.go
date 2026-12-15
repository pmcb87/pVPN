//go:build darwin

package vpn

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/YourDoritos/pvpn/internal/config"
)

// macOS kill-switch persistence (spec D11, §8.4). Unlike Linux there is no
// preboot.nft and no early-boot unit: the marker + pinned API IPs let
// pvpnd re-apply the pf rules itself at startup (see reapplyks_darwin.go).
// Paths are vars so tests can redirect them to a temp dir.
var (
	ksMarkerPath = filepath.Join(config.DataDir(), "killswitch.state")
	ksAPIIPsPath = filepath.Join(config.DataDir(), "api-ips.txt")
)

// WritePrebootKillSwitch persists the kill-switch marker and the pinned
// Proton API IPs. Named to match the Linux seam the shared connect flow
// calls; on macOS it writes no nft ruleset.
func WritePrebootKillSwitch(serverIP net.IP, apiIPs []net.IP) error {
	if err := os.MkdirAll(filepath.Dir(ksAPIIPsPath), 0o750); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	var b strings.Builder
	b.WriteString("# pVPN pinned Proton API IPs (macOS). Rewritten on each connect.\n")
	for _, ip := range apiIPs {
		if v4 := ip.To4(); v4 != nil {
			b.WriteString(v4.String())
			b.WriteByte('\n')
		}
	}
	if err := os.WriteFile(ksAPIIPsPath, []byte(b.String()), 0o640); err != nil {
		return fmt.Errorf("write %s: %w", ksAPIIPsPath, err)
	}
	f, err := os.OpenFile(ksMarkerPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return fmt.Errorf("create %s: %w", ksMarkerPath, err)
	}
	return f.Close()
}

// ClearPrebootKillSwitch removes the marker so a restart does not re-apply
// the kill switch. api-ips.txt is kept (harmless without the marker).
func ClearPrebootKillSwitch() error {
	if err := os.Remove(ksMarkerPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", ksMarkerPath, err)
	}
	return nil
}

// killSwitchMarkerExists reports whether the kill switch was active at the
// last connect (used by ForceCleanup and the startup re-apply).
func killSwitchMarkerExists() bool {
	_, err := os.Stat(ksMarkerPath)
	return err == nil
}

// LoadPinnedAPIIPs reads the persisted API IPs (empty on first run).
func LoadPinnedAPIIPs() []string {
	f, err := os.Open(ksAPIIPsPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	var ips []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if ip := net.ParseIP(line); ip != nil {
			ips = append(ips, ip.String())
		}
	}
	return ips
}
