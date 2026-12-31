package tui

import (
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/vpn"
)

func TestUseCompactStatus(t *testing.T) {
	if !useCompactStatus(50, 20) { // too narrow → compact
		t.Fatal("want compact at width 50")
	}
	if useCompactStatus(100, 30) { // roomy → full dashboard
		t.Fatal("want full dashboard at 100x30")
	}
}

// viewConnected must never panic across representative connected states and
// terminal sizes, and must respect the daemon-only latency rule.
func TestViewConnectedRenders(t *testing.T) {
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })

	// Daemon, tunnel, with live data: full dashboard at a roomy size.
	daemon := NewStatusModel()
	daemon.SetSize(100, 30)
	daemon.SetConnectedFromDaemon(&ipc.StatusData{
		State: "Connected", Server: "US#1", ServerIP: "1.2.3.4",
		Country: "US", EntryCountry: "CH", Protocol: "WireGuard",
		RxRate: 2048, TxRate: 1024, LatencyMS: 37, ExitIP: "203.0.113.9",
		IPStats: true, VPNIP: "185.98.169.79",
		RxBytes: 1 << 20, TxBytes: 1 << 19,
	})
	for i := 0; i < 5; i++ {
		daemon.hist.push(float64(1000+i*100), float64(500+i*50), float64(30+i))
	}
	out := daemon.viewConnected()
	if strings.TrimSpace(out) == "" {
		t.Fatal("daemon dashboard rendered empty")
	}
	if !strings.Contains(out, i18n.T("status.latency")) {
		t.Error("daemon dashboard should show a latency row")
	}
	if !strings.Contains(out, i18n.T("status.vpn_ip")) {
		t.Error("daemon dashboard should show the VPN IP row")
	}

	// Standalone, tunnel: no latency row/sparkline (lat series is zeros).
	standalone := NewStatusModel()
	standalone.SetSize(100, 30)
	standalone.SetConnected(vpn.ConnectionInfo{
		ServerName: "DE#2", ServerIP: "5.6.7.8", ServerCountry: "DE",
		ConnectedAt: daemon.connectedAt,
	})
	standalone.stats = &vpn.PeerStats{RxBytes: 100, TxBytes: 200}
	for i := 0; i < 5; i++ {
		standalone.hist.push(float64(1000+i*100), float64(500+i*50), 0)
	}
	out = standalone.viewConnected()
	if strings.Contains(out, i18n.T("status.latency")) {
		t.Error("standalone dashboard must not show a latency row")
	}
	// Live-probed IPs are daemon-only (no probe source in standalone).
	if strings.Contains(out, i18n.T("status.vpn_ip")) || strings.Contains(out, i18n.T("status.your_ip")) {
		t.Error("standalone dashboard must not show the live-IP rows")
	}

	// Proxy mode (daemon): proxy addresses present, kill-switch n/a.
	proxy := NewStatusModel()
	proxy.SetSize(100, 30)
	proxy.SetConnectedFromDaemon(&ipc.StatusData{
		State: "Connected", Server: "NL#3", Country: "NL", Mode: "proxy",
		ProxySOCKS5: "127.0.0.1:1080", ProxyHTTP: "127.0.0.1:8080", ProxyActive: 3,
	})
	out = proxy.viewConnected()
	if !strings.Contains(out, "127.0.0.1:1080") {
		t.Error("proxy dashboard should show the SOCKS5 address")
	}

	// Tiny terminal: must not panic and must fall back to the compact card.
	tiny := NewStatusModel()
	tiny.SetSize(40, 10)
	tiny.SetConnectedFromDaemon(&ipc.StatusData{
		State: "Connected", Server: "US#1", Country: "US",
	})
	if strings.TrimSpace(tiny.viewConnected()) == "" {
		t.Fatal("tiny viewConnected rendered empty")
	}
}
