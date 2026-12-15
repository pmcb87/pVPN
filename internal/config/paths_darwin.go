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
	// host tunnel is not implemented on macOS yet, so default to proxy.
	osDefaultConnectionMode = "proxy"
)
