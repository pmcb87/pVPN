//go:build darwin

package config

const (
	osConfigDir  = "/Library/Application Support/pvpn"
	osDataDir    = "/Library/Application Support/pvpn"
	osSocketPath = "/var/run/pvpn/pvpn.sock"

	// osSocketGroup is the group gating the config, data and socket. macOS
	// has no pvpn group, but every machine has admin (the owner is a member).
	osSocketGroup = "admin"

	// osDefaultConnectionMode is the connection mode of a fresh config. The
	// macOS full tunnel exists (M2, --mode tunnel) but is not yet field-tested
	// on real hardware, so a fresh config still defaults to proxy for now.
	osDefaultConnectionMode = "proxy"
)
