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
	// macOS full tunnel (M2) is now verified working on real hardware —
	// utun/pf routes, in-tunnel DNS, kill switch, clean teardown — so a fresh
	// config defaults to the full tunnel, matching Linux. Proxy mode stays
	// available via `mode = "proxy"` / `--mode proxy`.
	osDefaultConnectionMode = "tunnel"
)
