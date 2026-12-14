//go:build darwin

package network

import (
	"github.com/godbus/dbus/v5"
)

// DetectBackend on macOS always returns the scutil dynamic-store backend.
// macOS has neither /etc/resolv.conf-managed DNS nor the D-Bus services
// (NetworkManager / systemd-resolved) that the Linux detector probes, so the
// tunnel resolver is always installed via scutil (spec §8.3).
func DetectBackend() (DNSBackend, error) {
	return &scutilBackend{}, nil
}

// isServiceActive exists on darwin only so that nm.go and resolved.go — which
// are untagged and therefore compiled on every OS — still build here. Those
// backends are never selected by DetectBackend on macOS (it always returns
// scutilBackend), so this is dead code and simply reports no D-Bus service.
// The real implementation lives in detect.go (linux-only).
func isServiceActive(_ *dbus.Conn, _ string) bool { return false }
