package tui

// The status tab shows live-stats rows (M3, §10): transfer rate, DNS-probe
// latency, the live VPN IP / Your IP, and, in proxy mode, the proxied-connection
// count. Rate/latency are omitted while unknown; the IP rows render only when the
// daemon reports IP support (IPStats), so an older daemon leaves the view as it
// was rather than showing permanent placeholders.

import (
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/YourDoritos/pvpn/internal/ipc"
)

func TestStatusShowsRatesLatency(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State:     "connected",
		Server:    "US#1",
		Country:   "US",
		RxRate:    2048,
		TxRate:    1024,
		LatencyMS: 37,
	})

	out := strings.Join(m.statsRows(), "\n")
	if !strings.Contains(out, "↑1.0 KB/s") {
		t.Errorf("rate row missing upload rate:\n%s", out)
	}
	if !strings.Contains(out, "↓2.0 KB/s") {
		t.Errorf("rate row missing download rate:\n%s", out)
	}
	if !strings.Contains(out, "37 ms") {
		t.Errorf("latency row missing:\n%s", out)
	}
	// Not proxy mode: no proxied-connections row.
	if strings.Contains(out, i18n.T("status.proxy_active")) {
		t.Errorf("proxy-active row shown outside proxy mode:\n%s", out)
	}
}

func TestStatusOmitsUnknownStats(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State:   "connected",
		Server:  "US#1",
		Country: "US",
		RxRate:  2048,
		TxRate:  1024,
		// LatencyMS 0 -> latency row omitted.
	})

	out := strings.Join(m.statsRows(), "\n")
	if strings.Contains(out, "ms") {
		t.Errorf("latency row shown while unknown:\n%s", out)
	}
	// Rate is known, so it still renders.
	if !strings.Contains(out, "/s") {
		t.Errorf("rate row missing when rates are known:\n%s", out)
	}
}

func TestStatusShowsProxyActive(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State:       "connected",
		Server:      "US#1",
		Country:     "US",
		Mode:        "proxy",
		ProxyActive: 3,
	})

	out := strings.Join(m.statsRows(), "\n")
	label := i18n.T("status.proxy_active")
	if !strings.Contains(out, label) || !strings.Contains(out, "3") {
		t.Errorf("proxy-active row missing in proxy mode (label %q):\n%s", label, out)
	}
}

func TestStatusShowsLiveIPs(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State: "connected", Mode: "proxy", IPStats: true,
		VPNIP: "185.98.169.79", YourIP: "72.14.201.205",
		// ExitIP is still carried in StatusData but must no longer render.
		ExitIP: "203.0.113.9",
	})
	out := strings.Join(m.statsRows(), "\n")
	if !strings.Contains(out, i18n.T("status.vpn_ip")) || !strings.Contains(out, "185.98.169.79") {
		t.Errorf("VPN IP row missing: %q", out)
	}
	if !strings.Contains(out, i18n.T("status.your_ip")) || !strings.Contains(out, "72.14.201.205") {
		t.Errorf("Your IP row missing: %q", out)
	}
	if strings.Contains(out, "203.0.113.9") {
		t.Errorf("listed exit IP should no longer render: %q", out)
	}
}

func TestStatusIPProbingAndPreConnect(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{State: "connected", Mode: "tunnel", IPStats: true, IPProbing: true})
	if out := strings.Join(m.statsRows(), "\n"); !strings.Contains(out, i18n.T("status.ip_checking")) {
		t.Errorf("want checking…: %q", out)
	}
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State: "connected", Mode: "tunnel", IPStats: true,
		YourIP: "72.14.201.205", YourIPPreConnect: true,
	})
	if out := strings.Join(m.statsRows(), "\n"); !strings.Contains(out, i18n.T("status.ip_before_connect")) {
		t.Errorf("want (before connect) marker: %q", out)
	}
}

// With daemon IP support but no value yet and not probing, the row renders a dim
// "—" placeholder (regression guard for ipRowValue's empty/not-probing branch).
func TestStatusIPRowPlaceholderWhenEmpty(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{State: "connected", Mode: "tunnel", IPStats: true})
	out := strings.Join(m.statsRows(), "\n")
	if !strings.Contains(out, i18n.T("status.vpn_ip")) || !strings.Contains(out, "—") {
		t.Errorf("empty/not-probing row should render \"—\": %q", out)
	}
	if strings.Contains(out, i18n.T("status.ip_checking")) {
		t.Errorf("should not show checking… when not probing: %q", out)
	}
}

// A daemon that does not report IP support (older version: IPStats unset) must
// not show the IP rows at all — not even "—".
func TestStatusHidesIPRowsWithoutDaemonSupport(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{State: "connected", Mode: "tunnel", RxRate: 2048})
	out := strings.Join(m.statsRows(), "\n")
	if strings.Contains(out, i18n.T("status.vpn_ip")) || strings.Contains(out, i18n.T("status.your_ip")) {
		t.Errorf("IP rows shown for a daemon without IP support: %q", out)
	}
}

// A reconnect poll carries no IP data (IPStats false); UpdateDaemon must keep the
// last-good values rather than blanking the rows for a frame.
func TestStatusReconnectPollKeepsLastGoodIP(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	m := NewStatusModel()
	m.SetSize(80, 24)
	m.SetConnectedFromDaemon(&ipc.StatusData{
		State: "connected", Mode: "tunnel", IPStats: true, VPNIP: "185.98.169.79",
	})
	// Poll during a reconnect: no IP data, IPStats false.
	m, _ = m.UpdateDaemon(daemonStatsMsg{stats: &ipc.StatusData{State: "reconnecting"}}, nil)
	if out := strings.Join(m.statsRows(), "\n"); !strings.Contains(out, "185.98.169.79") {
		t.Errorf("last-good VPN IP lost on a reconnect poll: %q", out)
	}
}
