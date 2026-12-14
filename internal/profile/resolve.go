// Package profile resolves a saved connection profile ([[profile]], §9.2) to a
// concrete server. It is pure logic built on top of the existing internal/api
// selection code (FilterServers/FindFastestServer/FindServerByName); it only
// reads those exported helpers and never mutates api state.
package profile

import (
	"errors"
	"fmt"
	"strings"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
)

// ErrNeedsPaid marks a profile that only matches servers above the user's tier
// (the TUI marks these). It is wrapped in a descriptive error naming the
// profile, so callers use errors.Is to detect the needs-paid case.
var ErrNeedsPaid = errors.New("needs a paid plan")

// Resolve picks the server for p from servers, for a user of userTier.
//
// On failure it returns a descriptive error that names the profile and the
// reason (§12). ErrNeedsPaid is wrapped when a match exists only above the
// user's tier; a genuine no-match returns a plain error so the two cases are
// distinguishable via errors.Is.
func Resolve(servers []api.LogicalServer, p config.ProfileConfig, userTier int) (*api.LogicalServer, error) {
	kind, arg := splitTarget(p.Target)
	feat := filterFeatures(p.Filters)
	switch kind {
	case "fastest":
		return resolveFilter(servers, api.ServerFilter{
			OnlineOnly: true,
			SecureCore: feat.sc, P2P: feat.p2p, Tor: feat.tor, Streaming: feat.stream,
		}, userTier, p.Name)
	case "country":
		return resolveFilter(servers, api.ServerFilter{
			Country:    arg,
			OnlineOnly: true,
			SecureCore: feat.sc, P2P: feat.p2p, Tor: feat.tor, Streaming: feat.stream,
		}, userTier, p.Name)
	case "city":
		cc, city, ok := splitCity(arg)
		if !ok {
			return nil, fmt.Errorf("profile %q: invalid city target %q", p.Name, p.Target)
		}
		f := api.ServerFilter{
			Country:    cc,
			OnlineOnly: true,
			SecureCore: feat.sc, P2P: feat.p2p, Tor: feat.tor, Streaming: feat.stream,
		}
		if s := firstCity(api.FilterServers(servers, f, userTier), city); s != nil {
			return s, nil
		}
		// Second pass ignoring tier: distinguishes "needs a paid plan" from
		// "no match at all".
		if s := firstCity(api.FilterServers(servers, f, api.ServerTierVisionary), city); s != nil {
			return nil, fmt.Errorf("profile %q: %w", p.Name, ErrNeedsPaid)
		}
		return nil, fmt.Errorf("profile %q: no online server matches this profile", p.Name)
	case "server":
		s := api.FindServerByName(servers, arg)
		if s == nil {
			return nil, fmt.Errorf("profile %q: server %q not found", p.Name, arg)
		}
		if !s.IsOnline() {
			return nil, fmt.Errorf("profile %q: server %q is offline", p.Name, arg)
		}
		if s.EffectiveTier() > userTier {
			return nil, fmt.Errorf("profile %q: server %q %w", p.Name, arg, ErrNeedsPaid)
		}
		return s, nil
	default:
		return nil, fmt.Errorf("profile %q: invalid target %q", p.Name, p.Target)
	}
}

// resolveFilter runs the tier-aware two-pass selection used by the "fastest"
// and "country" targets: first within the user's tier, then ignoring tier to
// tell "needs a paid plan" apart from "no match".
func resolveFilter(servers []api.LogicalServer, f api.ServerFilter, userTier int, name string) (*api.LogicalServer, error) {
	if s := api.FindFastestServer(servers, f, userTier); s != nil {
		return s, nil
	}
	if s := api.FindFastestServer(servers, f, api.ServerTierVisionary); s != nil {
		return nil, fmt.Errorf("profile %q: %w", name, ErrNeedsPaid)
	}
	return nil, fmt.Errorf("profile %q: no online server matches this profile", name)
}

// features is the set of feature filters requested by a profile.
type features struct {
	sc, p2p, tor, stream bool
}

// filterFeatures maps validated filter strings to feature booleans. It is
// defensive: unknown strings are ignored (Task 0 already validates them).
func filterFeatures(filters []string) features {
	var f features
	for _, name := range filters {
		switch strings.ToLower(name) {
		case "p2p":
			f.p2p = true
		case "secure_core":
			f.sc = true
		case "tor":
			f.tor = true
		case "streaming":
			f.stream = true
		}
	}
	return f
}

// splitTarget splits a target into its kind and argument by the first ':'.
// "fastest" has no argument. The kind is lowercased; the argument keeps its
// original case (server names and cities are case-sensitive to the user).
func splitTarget(target string) (kind, arg string) {
	if i := strings.IndexByte(target, ':'); i >= 0 {
		return strings.ToLower(target[:i]), target[i+1:]
	}
	return strings.ToLower(target), ""
}

// splitCity splits a "CC/City" city argument. ok is false when either part is
// empty or the separator is missing.
func splitCity(arg string) (cc, city string, ok bool) {
	i := strings.IndexByte(arg, '/')
	if i < 0 {
		return "", "", false
	}
	cc = strings.TrimSpace(arg[:i])
	city = strings.TrimSpace(arg[i+1:])
	if cc == "" || city == "" {
		return "", "", false
	}
	return cc, city, true
}

// firstCity returns the first server in list whose City matches city
// case-insensitively (ServerFilter has no city field, so the city match is
// done here on an already country-filtered, score-sorted list).
func firstCity(list []api.LogicalServer, city string) *api.LogicalServer {
	for i := range list {
		if strings.EqualFold(list[i].City, city) {
			return &list[i]
		}
	}
	return nil
}
