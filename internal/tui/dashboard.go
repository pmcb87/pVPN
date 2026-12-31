package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/charmbracelet/lipgloss"
)

// useCompactStatus reports whether the connected view should fall back to the
// single-column card instead of the full dashboard. The dashboard needs room
// for a header strip, a throughput graph and two side-by-side panels, so a
// narrow or short terminal uses the compact card. Pure, so it is unit-tested.
func useCompactStatus(w, h int) bool { return w < 60 || h < 12 }

// viewConnected draws the connected Status view: the full dashboard when there
// is room, otherwise the compact card. The compact card is also used as a
// safety net if the composed dashboard would overflow the height budget.
func (m StatusModel) viewConnected() string {
	if useCompactStatus(m.width, m.height) {
		return m.viewConnectedCompact()
	}
	return m.viewConnectedDashboard()
}

// viewConnectedDashboard composes the connected dashboard: a header strip, a
// throughput panel, and a Connection/Live panel pair side by side. Everything
// is sized to m.width/m.height and centered in the same vertical budget the
// compact card uses (m.height-1 rows; the app-level footer owns the last row).
func (m StatusModel) viewConnectedDashboard() string {
	dashW := m.width - 2
	if dashW > 100 {
		dashW = 100
	}
	if dashW < 1 {
		dashW = 1
	}
	budget := m.height - 1
	if budget < 1 {
		budget = 1
	}

	header := m.dashHeader(dashW)

	leftTotal := dashW / 2
	rightTotal := dashW - leftTotal
	panels := m.dashPanels(leftTotal, rightTotal)

	// Give the throughput graph whatever vertical room is left after the
	// fixed-height header and panels, clamped to a sane range. The chart
	// backend needs h>=2; if even that does not fit, drop to the compact card.
	thBudget := budget - lipgloss.Height(header) - lipgloss.Height(panels)
	graphH := thBudget - 4 // panel title + rate labels + top/bottom border
	if graphH > 6 {
		graphH = 6
	}
	if graphH < 3 { // renderThroughput needs h>=3 (h==2 renders a "NaN" axis)
		return m.viewConnectedCompact()
	}

	dash := lipgloss.JoinVertical(lipgloss.Left,
		header,
		m.dashThroughput(dashW, graphH),
		panels,
	)
	if lipgloss.Height(dash) > budget {
		return m.viewConnectedCompact()
	}
	return lipgloss.Place(m.width, budget, lipgloss.Center, lipgloss.Center, dash)
}

// dashHeader is the top strip: connection badge, server + country (+ flag),
// the entry→exit route when present, and the connected duration — on a single
// line so the dashboard stays short enough for common terminal heights.
func (m StatusModel) dashHeader(totalW int) string {
	flag := countryFlag(m.country)
	badge := StyleBadgeSuccess.Render(i18n.T("status.connected"))

	route := fmt.Sprintf("%s %s", flag, m.country)
	if m.entryCountry != "" {
		route = fmt.Sprintf("%s %s -> %s %s",
			countryFlag(m.entryCountry), m.entryCountry, flag, m.country)
	}
	duration := formatDuration(time.Since(m.connectedAt).Round(time.Second))

	line := lipgloss.JoinHorizontal(lipgloss.Center,
		badge, "  ",
		StyleNormal.Render(fmt.Sprintf("%s %s", flag, m.serverName)),
		"   ",
		StyleDim.Render(route+"  ·  "+duration),
	)
	return StyleActiveBox.Padding(0, 1).Width(totalW - 2).Render(line)
}

// dashThroughput is the throughput panel: a title, the current up/down rate
// labels, and the dual-series graph (or a "waiting for traffic" hint when
// there are no samples yet or the panel is too small for a chart).
func (m StatusModel) dashThroughput(totalW, graphH int) string {
	innerW := totalW - 4 // borders (2) + horizontal padding (1 each side)
	if innerW < 1 {
		innerW = 1
	}

	rx, tx, _ := m.hist.series()

	rates := StyleDownload.Render("↓ "+formatBytes(m.rxRate)+"/s") +
		"  " + StyleUpload.Render("↑ "+formatBytes(m.txRate)+"/s")

	// Right-aligned span label: how much wall-clock time the graph currently
	// covers. It grows as the ring fills and caps at maxGraphWindow (see
	// throughputInnerWidth). Hidden when there is nothing to span or no room.
	if n := len(rx); n > 1 {
		span := "last " + formatDuration(time.Duration(n-1)*histSampleInterval)
		if gap := innerW - lipgloss.Width(rates) - lipgloss.Width(span); gap >= 1 {
			rates += strings.Repeat(" ", gap) + StyleDim.Render(span)
		}
	}

	var graph string
	if len(rx) > 0 {
		graph = renderThroughput(rx, tx, innerW, graphH)
	}
	if graph == "" {
		graph = StyleDim.Render(i18n.T("status.waiting_traffic"))
	}

	content := lipgloss.JoinVertical(lipgloss.Left,
		StylePanelTitle.Render(i18n.T("status.panel_throughput")),
		rates,
		graph,
	)
	return StyleBox.Padding(0, 1).Width(totalW - 2).Render(content)
}

// dashPanels joins the Connection and Live panels side by side, padded to a
// common height so their borders line up.
func (m StatusModel) dashPanels(leftTotal, rightTotal int) string {
	conn := m.dashConnectionContent()
	live := m.dashLiveContent(rightTotal - 4)
	h := max(lipgloss.Height(conn), lipgloss.Height(live))

	connBox := StyleBox.Padding(0, 1).Width(leftTotal - 2).Height(h).Render(conn)
	liveBox := StyleBox.Padding(0, 1).Width(rightTotal - 2).Height(h).Render(live)
	return lipgloss.JoinHorizontal(lipgloss.Top, connBox, liveBox)
}

// dashConnectionContent is the Connection panel body: mode, server IP and
// protocol in tunnel mode, or the proxy listener addresses plus the
// kill-switch-not-applicable note in proxy mode.
func (m StatusModel) dashConnectionContent() string {
	rows := []string{StylePanelTitle.Render(i18n.T("status.panel_connection"))}

	modeKey := "settings.mode_tunnel"
	if m.mode == "proxy" {
		modeKey = "settings.mode_proxy"
	}
	rows = append(rows, kvRow(i18n.T("status.mode"), i18n.T(modeKey)))

	if m.mode == "proxy" {
		rows = append(rows, kvRow(i18n.T("status.proxy_socks5"), m.proxySocks5))
		if m.proxyHTTP != "" {
			rows = append(rows, kvRow(i18n.T("status.proxy_http"), m.proxyHTTP))
		}
		rows = append(rows, kvRow(i18n.T("status.killswitch"), i18n.T("status.killswitch_na")))
	} else {
		if m.info.ServerIP != "" {
			rows = append(rows, kvRow(i18n.T("status.server_ip"), m.info.ServerIP))
		}
		if m.protocol != "" {
			rows = append(rows, kvRow(i18n.T("settings.protocol"), m.protocol))
		}
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}

// dashLiveContent is the Live panel body: the live VPN IP / Your IP pair, byte
// totals, the forwarded port, the proxied-connection count in proxy mode, and —
// daemon mode only — a latency row with a sparkline of the recent latency
// series. innerW bounds the sparkline width. In standalone mode the latency row
// is omitted entirely because there is no latency source (the series is all
// zeros).
func (m StatusModel) dashLiveContent(innerW int) string {
	rows := []string{StylePanelTitle.Render(i18n.T("status.panel_live"))}

	if m.fromDaemon && m.ipStats {
		// Live-probed IPs exist only in daemon mode and only on a daemon that
		// reports them; omit in standalone (no probe) and against an older daemon.
		rows = append(rows,
			kvRow(i18n.T("status.vpn_ip"), ipRowValue(m.vpnIP, false, m.ipProbing)),
			kvRow(i18n.T("status.your_ip"), ipRowValue(m.yourIP, m.yourIPPreConnect, m.ipProbing)),
		)
	}
	if m.stats != nil {
		rows = append(rows,
			kvRow(i18n.T("status.download"), formatBytes(m.stats.RxBytes)),
			kvRow(i18n.T("status.upload"), formatBytes(m.stats.TxBytes)),
		)
	}
	if m.forwardedPort > 0 {
		value := fmt.Sprintf("%d", m.forwardedPort)
		if m.forwardedProto != "" {
			value += " (" + m.forwardedProto + ")"
		}
		switch m.portForwardLocal {
		case "relaying":
			value += " — " + i18n.T("status.pf_relaying")
		case "no-local-listener":
			value += " — " + i18n.T("status.pf_no_local")
		}
		rows = append(rows, kvRow(i18n.T("status.port_forward"), value))
	}
	if m.mode == "proxy" {
		rows = append(rows, kvRow(i18n.T("status.proxy_active"), fmt.Sprintf("%d", m.proxyActive)))
	}
	// Daemon mode only, and only once a real latency is known: the row and its
	// sparkline appear and disappear together (standalone has no latency
	// source, and the first probe has not landed while latencyMS is 0).
	if m.fromDaemon && m.latencyMS > 0 {
		rows = append(rows, kvRow(i18n.T("status.latency"), fmt.Sprintf("%d ms", m.latencyMS)))
		if _, _, lat := m.hist.series(); len(lat) > 0 {
			// renderSparkline colours each column itself (latency heat gradient).
			if spark := renderSparkline(lat, innerW); spark != "" {
				rows = append(rows, spark)
			}
		}
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}
