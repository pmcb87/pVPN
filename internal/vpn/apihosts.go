package vpn

import (
	"fmt"
	"net"
	"net/url"
)

// ResolveAPIHosts resolves the host portion of apiBaseURL to its IPv4
// addresses. Called by the connection layer before Enable so the resolved
// IPs can be seeded into the kill switch's reconnect set while DNS is
// still freely available. Returns an error on parse/lookup failure — the
// caller must decide whether to proceed without an API pinhole.
func ResolveAPIHosts(apiBaseURL string) ([]net.IP, error) {
	u, err := url.Parse(apiBaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse API URL: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("empty host in API URL %q", apiBaseURL)
	}

	addrs, err := net.LookupHost(host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}

	var ips []net.IP
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip != nil {
			if v4 := ip.To4(); v4 != nil {
				ips = append(ips, v4)
			}
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IPv4 addresses for %s", host)
	}
	return ips, nil
}
