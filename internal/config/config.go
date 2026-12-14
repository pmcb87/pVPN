package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config represents the application configuration.
type Config struct {
	Connection ConnectionConfig `toml:"connection"`
	Proxy      ProxyConfig      `toml:"proxy"`
	Features   FeaturesConfig   `toml:"features"`
	Server     ServerConfig     `toml:"server"`
	DNS        DNSConfig        `toml:"dns"`
	UI         UIConfig         `toml:"ui"`

	// Profiles are parsed from [[profile]] blocks by loadProfiles, not by the
	// main toml.Decode (that path is brittle, D12). Emitted on Save.
	Profiles        []ProfileConfig  `toml:"-"`
	ProfileWarnings []ProfileWarning `toml:"-"` // diagnostics; never written to disk
}

// ProfileConfig is one saved connection profile ([[profile]], §9.1).
// Omitted inheriting fields keep their zero value (nil / "") and mean
// "inherit the global setting at connect time".
type ProfileConfig struct {
	Name           string   `toml:"name"`
	Target         string   `toml:"target"`             // "fastest" | "country:CC" | "city:CC/City" | "server:NAME"
	Filters        []string `toml:"filters,omitempty"`  // any of "p2p","secure_core","tor","streaming"
	Mode           string   `toml:"mode,omitempty"`     // "tunnel"|"proxy"; "" = [connection] mode
	Protocol       string   `toml:"protocol,omitempty"` // "smart"|"wireguard"|"stealth"; "" = global
	Netshield      *int     `toml:"netshield,omitempty"`
	PortForwarding *bool    `toml:"port_forwarding,omitempty"`
	Killswitch     *bool    `toml:"killswitch,omitempty"` // tunnel mode only; ignored in proxy mode
}

// ProfileWarning records a profile that was skipped (D12). Never persisted.
type ProfileWarning struct {
	Profile string // the [[profile]] name, or "#N" when the name is missing/unreadable
	Key     string // the offending key, or "" when the whole profile is at fault
	Reason  string // short human-readable reason
}

var allowedProfileKeys = map[string]bool{
	"name": true, "target": true, "filters": true, "mode": true,
	"protocol": true, "netshield": true, "port_forwarding": true, "killswitch": true,
}

var validProfileFilters = map[string]bool{"p2p": true, "secure_core": true, "tor": true, "streaming": true}

var (
	countryTargetRe = regexp.MustCompile(`^country:[A-Za-z]{2}$`)
	cityTargetRe    = regexp.MustCompile(`^city:[A-Za-z]{2}/.+$`)
	decodeErrKeyRe  = regexp.MustCompile(`last key "(?:profile\.)?([^"]+)"`)
)

type UIConfig struct {
	// Language is "auto" to follow the system locale, or a language code
	// such as "en" or "de". See internal/i18n.
	Language string `toml:"language"`
}

type ConnectionConfig struct {
	Mode        string `toml:"mode"`         // "tunnel" or "proxy"; default is tunnel on Linux, proxy on macOS
	Protocol    string `toml:"protocol"`     // "wireguard" | "stealth"
	DefaultPort int    `toml:"default_port"` // 51820
	KillSwitch  bool   `toml:"killswitch"`
	AutoConnect bool   `toml:"auto_connect"`
	// AutoConnectProfile names a [[profile]] to connect on daemon start.
	AutoConnectProfile string `toml:"auto_connect_profile,omitempty"`
	Reconnect          bool   `toml:"reconnect"`
}

// ProxyConfig configures the local SOCKS5/HTTP proxy listeners used in
// proxy mode. Addresses must be loopback (enforced by the proxy server).
type ProxyConfig struct {
	Socks5Listen string `toml:"socks5_listen"` // e.g. "127.0.0.1:1080"
	HTTPListen   string `toml:"http_listen"`   // e.g. "127.0.0.1:3128"; "" disables HTTP
}

// Validate checks config-level proxy invariants. Loopback and
// address-in-use are enforced later by the proxy server.
func (c ProxyConfig) Validate() error {
	if c.Socks5Listen == "" {
		return errors.New("proxy.socks5_listen is required in proxy mode")
	}
	return nil
}

type FeaturesConfig struct {
	NetShield      int  `toml:"netshield"` // 0=off, 1=malware, 2=malware+ads+trackers
	VPNAccelerator bool `toml:"vpn_accelerator"`
	ModerateNAT    bool `toml:"moderate_nat"`
	PortForwarding bool `toml:"port_forwarding"`
}

type ServerConfig struct {
	DefaultCountry   string   `toml:"default_country"`
	PreferP2P        bool     `toml:"prefer_p2p"`
	PreferSecureCore bool     `toml:"prefer_secure_core"`
	LastServer       string   `toml:"last_server"`
	LastCountry      string   `toml:"last_country"`
	History          []string `toml:"history"` // Last 10 connected server names
	// Persisted filter state
	FilterTor        bool `toml:"filter_tor"`
	FilterStreaming  bool `toml:"filter_streaming"`
	FilterSecureCore bool `toml:"filter_secure_core"`
	FilterP2P        bool `toml:"filter_p2p"`
}

// AddHistory adds a server to the connection history (most recent first, max 10).
func (c *Config) AddHistory(serverName string) {
	// Remove duplicate if exists
	filtered := make([]string, 0, len(c.Server.History))
	for _, h := range c.Server.History {
		if h != serverName {
			filtered = append(filtered, h)
		}
	}
	// Prepend
	c.Server.History = append([]string{serverName}, filtered...)
	if len(c.Server.History) > 10 {
		c.Server.History = c.Server.History[:10]
	}
}

type DNSConfig struct {
	CustomDNS []string `toml:"custom_dns"`
}

// DefaultConfig returns the default configuration.
func DefaultConfig() *Config {
	return &Config{
		Connection: ConnectionConfig{
			Mode:        osDefaultConnectionMode,
			Protocol:    "smart",
			DefaultPort: 51820,
			KillSwitch:  true,
			AutoConnect: false,
			Reconnect:   true,
		},
		Proxy: ProxyConfig{
			Socks5Listen: "127.0.0.1:1080",
			HTTPListen:   "127.0.0.1:3128",
		},
		Features: FeaturesConfig{
			NetShield:      0,
			VPNAccelerator: true,
			ModerateNAT:    false,
			PortForwarding: false,
		},
		Server: ServerConfig{},
		DNS:    DNSConfig{},
		UI:     UIConfig{Language: "auto"},
	}
}

// Load reads the config from disk. If the file doesn't exist, returns defaults.
func Load() (*Config, error) {
	cfg := DefaultConfig()

	path := ConfigFile()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if os.IsPermission(err) {
		// The config lives at /etc/pvpn/config.toml, mode 0660 root:pvpn.
		// A bare "permission denied" here sends people chasing their
		// package manager (see issue #4) when the real cause is almost
		// always that `usermod -aG pvpn` has not taken effect in the
		// current login session yet.
		return nil, fmt.Errorf("cannot read %s: %w\n"+
			"This file is readable by the %q group. If you have just run\n"+
			"  sudo usermod -aG %s $USER\n"+
			"the change does not apply to shells that were already open. "+
			"Open a new shell, or run: newgrp %s",
			path, err, SocketGroup, SocketGroup, SocketGroup)
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	cfg.loadProfiles(string(data))

	return cfg, nil
}

// loadProfiles leniently parses [[profile]] blocks. A malformed profile is
// skipped and recorded in ProfileWarnings; it never fails Load (D12).
func (c *Config) loadProfiles(data string) {
	var shim struct {
		Profile []toml.Primitive `toml:"profile"`
	}
	md, err := toml.Decode(data, &shim)
	if err != nil {
		return // profile array itself unparseable; main decode already succeeded on the rest
	}
	seen := make(map[string]bool)
	for i, prim := range shim.Profile {
		label := fmt.Sprintf("#%d", i+1)

		// Enumerate present keys (case-insensitive) for name + unknown-key detection.
		var raw map[string]any
		if err := md.PrimitiveDecode(prim, &raw); err != nil {
			c.warnProfile(label, "", "unreadable profile")
			continue
		}
		lc := make(map[string]any, len(raw))
		for k, v := range raw {
			lc[strings.ToLower(k)] = v
		}
		if n, ok := lc["name"].(string); ok && n != "" {
			label = n
		}
		unknown := ""
		for k := range lc {
			if !allowedProfileKeys[k] {
				unknown = k
				break
			}
		}
		if unknown != "" {
			c.warnProfile(label, unknown, "unknown key")
			continue
		}

		// Typed decode: validates value types (e.g. netshield must be int).
		var pc ProfileConfig
		if err := md.PrimitiveDecode(prim, &pc); err != nil {
			c.warnProfile(label, keyFromDecodeErr(err), "invalid value")
			continue
		}
		if pc.Name == "" {
			c.warnProfile(label, "name", "missing name")
			continue
		}
		if seen[strings.ToLower(pc.Name)] {
			c.warnProfile(pc.Name, "name", "duplicate name")
			continue
		}
		if key, reason := validateProfile(&pc); key != "" || reason != "" {
			c.warnProfile(pc.Name, key, reason)
			continue
		}
		seen[strings.ToLower(pc.Name)] = true
		c.Profiles = append(c.Profiles, pc)
	}
}

func (c *Config) warnProfile(profile, key, reason string) {
	c.ProfileWarnings = append(c.ProfileWarnings, ProfileWarning{Profile: profile, Key: key, Reason: reason})
}

// keyFromDecodeErr extracts the offending key from a BurntSushi decode error
// ("... (last key \"profile.netshield\"): ..."); "" when not found.
func keyFromDecodeErr(err error) string {
	if m := decodeErrKeyRe.FindStringSubmatch(err.Error()); m != nil {
		return m[1]
	}
	return ""
}

// validateProfile returns the offending key and a reason, or "", "" when valid.
func validateProfile(p *ProfileConfig) (key, reason string) {
	t := strings.ToLower(p.Target)
	switch {
	case t == "fastest":
	case countryTargetRe.MatchString(t):
	case cityTargetRe.MatchString(t):
	case strings.HasPrefix(t, "server:") && len(p.Target) > len("server:"):
	default:
		return "target", "invalid target"
	}
	for _, f := range p.Filters {
		if !validProfileFilters[strings.ToLower(f)] {
			return "filters", "unknown filter " + f
		}
	}
	if m := strings.ToLower(p.Mode); m != "" && m != "tunnel" && m != "proxy" {
		return "mode", "must be tunnel or proxy"
	}
	if pr := strings.ToLower(p.Protocol); pr != "" && pr != "smart" && pr != "wireguard" && pr != "stealth" {
		return "protocol", "must be smart, wireguard or stealth"
	}
	if p.Netshield != nil && (*p.Netshield < 0 || *p.Netshield > 2) {
		return "netshield", "must be 0, 1 or 2"
	}
	return "", ""
}

// Save writes the config to disk.
func (c *Config) Save() error {
	if err := EnsureDirs(); err != nil {
		return err
	}

	path := ConfigFile()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0660)
	if err != nil {
		return fmt.Errorf("open config file: %w", err)
	}
	defer f.Close()

	encoder := toml.NewEncoder(f)
	// The embedded Config.Profiles is toml:"-"; the outer explicit Profiles
	// field shadows it so [[profile]] blocks are emitted exactly once.
	wrapper := struct {
		*Config
		Profiles []ProfileConfig `toml:"profile,omitempty"`
	}{Config: c, Profiles: c.Profiles}
	if err := encoder.Encode(wrapper); err != nil {
		return err
	}
	FixFileOwnership(path)
	return nil
}

// Reload re-reads the config from disk into this struct, picking up any
// changes made by other processes. Call this before modifying + Save()
// to avoid clobbering changes from the TUI or daemon.
func (c *Config) Reload() {
	fresh, err := Load()
	if err != nil {
		return
	}
	*c = *fresh
}
