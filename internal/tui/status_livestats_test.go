package tui

// The status tab gained live-stats rows (M3, §10): transfer rate, DNS-probe
// latency, the server's exit IP and, in proxy mode, the proxied-connection
// count. Each row is omitted while its value is unknown (zero / empty) so an
// older daemon that never sends them leaves the view as it was.

import (
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/YourDoritos/pvpn/internal/ipc"
)

func TestStatusShowsRatesLatencyExit(t *testing.T) {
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
		ExitIP:    "203.0.113.9",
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
	if !strings.Contains(out, "203.0.113.9") {
		t.Errorf("exit IP row missing:\n%s", out)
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
		// LatencyMS 0, ExitIP "" -> both rows omitted.
	})

	out := strings.Join(m.statsRows(), "\n")
	if strings.Contains(out, "ms") {
		t.Errorf("latency row shown while unknown:\n%s", out)
	}
	if strings.Contains(out, i18n.T("status.exit_ip")) {
		t.Errorf("exit IP row shown while empty:\n%s", out)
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
