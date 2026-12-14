//go:build linux

package config

const (
	osConfigDir  = "/etc/pvpn"
	osDataDir    = "/var/lib/pvpn"
	osSocketPath = "/run/pvpn/pvpn.sock"

	// osSocketGroup is the group gating the config, data and socket.
	osSocketGroup = "pvpn"

	// osDefaultConnectionMode is the connection mode of a fresh config.
	osDefaultConnectionMode = "tunnel"
)
