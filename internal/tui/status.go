package tui

import (
	"fmt"
	"time"

	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/vpn"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type tickMsg time.Time

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type StatusModel struct {
	width, height    int
	state            string
	serverName       string
	country          string
	entryCountry     string
	connectedAt      time.Time
	forwardedPort    uint16
	forwardedProto   string
	portForwardLocal string
	info             vpn.ConnectionInfo
	stats            *vpn.PeerStats
	err              error
	spinnerIdx       int
	mode             string
	protocol         string
	proxySocks5      string
	proxyHTTP        string

	// fromDaemon distinguishes a daemon-backed connection (full StatusData,
	// real latency) from a standalone one (no latency source — the lat
	// series is all zeros). The dashboard's latency row + sparkline render
	// only when this is true. Set by the daemon connect paths, cleared by
	// the standalone connect path and on disconnect.
	fromDaemon bool

	// Live stats (M3, §10). Zero/empty while unknown; each row is omitted
	// until its value arrives, so an older daemon leaves the view unchanged.
	rxRate           int64  // bytes/s, averaged daemon-side
	txRate           int64  // bytes/s
	latencyMS        int64  // DNS-probe RTT to the tunnel DNS
	vpnIP            string // observed VPN egress IP (live)
	yourIP           string // real IP (live in proxy; pre-connect capture in tunnel)
	yourIPPreConnect bool   // yourIP is a pre-connect snapshot (tunnel mode)
	ipProbing        bool   // initial probe in flight ("checking…")
	ipStats          bool   // daemon reports live IP rows (gates them off for an older daemon)
	proxyActive      int    // open proxied connections (proxy mode)

	// Rolling throughput/latency samples for the (future) graph. Fed live
	// from the daemon poll and the standalone byte-counter delta; a later
	// task renders hist. lastRx/lastTx/lastSampleAt back the standalone
	// delta computation.
	hist         rateHistory
	lastSampleAt time.Time
	lastRx       int64
	lastTx       int64
}

// defaultHistCap is the ring's INITIAL capacity only. SetSize resizes it to
// throughputInnerWidth(w) on the first WindowSizeMsg, so 120 is not the live
// window — it just bounds the buffer until the terminal width is known.
const defaultHistCap = 120

// histSampleInterval is the graph-sample cadence, independent of tick
// frequency. It is just under the 2s TickCmd interval so a legitimate ~2s
// tick always passes but sub-interval duplicate/overlapping ticks are dropped.
const histSampleInterval = 1500 * time.Millisecond

// maxGraphWindow caps how much history the throughput graph shows. Without it,
// the window (and the "last …" label) would scale with terminal width without
// bound; this keeps the x-axis to at most ~5 minutes even on very wide
// terminals. throughputInnerWidth converts it to a sample count.
const maxGraphWindow = 5 * time.Minute

// dueForSample reports whether enough real time has elapsed since the last
// graph sample. A zero `last` (first sample / after disconnect) is always due.
func dueForSample(last, now time.Time) bool { return now.Sub(last) >= histSampleInterval }

func NewStatusModel() StatusModel {
	return StatusModel{state: "disconnected", hist: newRateHistory(defaultHistCap)}
}

// throughputInnerWidth returns a reasonable inner width for the (future)
// throughput panel: the content width minus box chrome, clamped to a sane
// minimum. It bounds how many samples the graph can show; the later
// dashboard task owns exact panel geometry.
func throughputInnerWidth(w int) int {
	n := w - 4 // borders/padding budget; the later dashboard task may refine this
	if n < 10 {
		n = 10
	}
	if maxSamples := int(maxGraphWindow / histSampleInterval); n > maxSamples {
		n = maxSamples // cap the window so the x-axis never exceeds maxGraphWindow
	}
	return n
}

func (m *StatusModel) SetSize(w, h int) {
	m.width = w
	m.height = h
	m.hist.resize(throughputInnerWidth(w))
}

func (m *StatusModel) SetConnecting(name, country string) {
	m.state = "connecting"
	m.serverName = name
	m.country = country
	m.err = nil
}

func (m *StatusModel) SetConnected(info vpn.ConnectionInfo) {
	m.state = "connected"
	m.info = info
	m.serverName = info.ServerName
	m.country = info.ServerCountry
	m.entryCountry = info.EntryCountry
	m.connectedAt = info.ConnectedAt
	m.forwardedPort = info.ForwardedPort
	m.forwardedProto = info.ForwardedProto
	m.portForwardLocal = info.PortForwardLocal
	m.fromDaemon = false
	m.err = nil
}

func (m *StatusModel) SetReconnecting()   { m.state = "reconnecting" }
func (m *StatusModel) SetError(err error) { m.state = "error"; m.err = err }
func (m *StatusModel) SetDisconnected() {
	m.state = "disconnected"
	m.stats = nil
	m.forwardedPort = 0
	m.forwardedProto = ""
	m.portForwardLocal = ""
	m.entryCountry = ""
	m.mode = ""
	m.protocol = ""
	m.proxySocks5 = ""
	m.proxyHTTP = ""
	m.fromDaemon = false
	m.rxRate = 0
	m.txRate = 0
	m.latencyMS = 0
	m.vpnIP = ""
	m.yourIP = ""
	m.yourIPPreConnect = false
	m.ipProbing = false
	m.ipStats = false
	m.proxyActive = 0
	m.hist.clear()
	m.lastSampleAt = time.Time{}
	m.lastRx = 0
	m.lastTx = 0
}

// sampleStandalone computes this interval's byte/sec rates from the previous
// counters over real elapsed time. A zero prevAt means no previous sample yet,
// so it returns 0,0 (avoids a huge spike on the first tick).
func sampleStandalone(prevRx, prevTx, nowRx, nowTx int64, prevAt, now time.Time) (rx, tx float64) {
	if prevAt.IsZero() {
		return 0, 0
	}
	return rateFromDelta(prevRx, prevTx, nowRx, nowTx, now.Sub(prevAt))
}

// Daemon mode setters
//
// SetConnectedDaemon is the lightweight setter used by the IPC
// state-changed event handler — the event payload only carries the
// server name, country, and entry country, so this function deliberately
// does NOT touch ServerIP / ForwardedPort / Duration. A pollDaemonStatus
// follow-up should fire right after to repopulate those from a full
// StatusData. We also avoid resetting connectedAt when we were already
// connected: a reconnect event would otherwise snap the displayed
// Duration back to 0s mid-session.
func (m *StatusModel) SetConnectedDaemon(server, country, entryCountry string) {
	wasConnected := m.state == "connected"
	m.state = "connected"
	m.serverName = server
	m.country = country
	m.entryCountry = entryCountry
	if !wasConnected || m.connectedAt.IsZero() {
		m.connectedAt = time.Now()
	}
	m.fromDaemon = true
	m.err = nil
}

func (m *StatusModel) SetConnectedFromDaemon(data *ipc.StatusData) {
	m.state = "connected"
	m.serverName = data.Server
	m.country = data.Country
	m.entryCountry = data.EntryCountry
	m.connectedAt = time.Now().Add(-time.Duration(data.Duration) * time.Second)
	m.forwardedPort = data.ForwardedPort
	m.forwardedProto = data.ForwardedProto
	m.portForwardLocal = data.PortForwardLocal
	m.mode = data.Mode
	m.protocol = data.Protocol
	m.proxySocks5 = data.ProxySOCKS5
	m.proxyHTTP = data.ProxyHTTP
	m.rxRate = data.RxRate
	m.txRate = data.TxRate
	m.latencyMS = data.LatencyMS
	m.vpnIP = data.VPNIP
	m.yourIP = data.YourIP
	m.yourIPPreConnect = data.YourIPPreConnect
	m.ipProbing = data.IPProbing
	m.ipStats = data.IPStats
	m.proxyActive = data.ProxyActive
	m.info = vpn.ConnectionInfo{
		ServerName:     data.Server,
		ServerIP:       data.ServerIP,
		ServerCountry:  data.Country,
		EntryCountry:   data.EntryCountry,
		ConnectedAt:    m.connectedAt,
		State:          vpn.StateConnected,
		ForwardedPort:  data.ForwardedPort,
		ForwardedProto: data.ForwardedProto,
	}
	m.fromDaemon = true
	if data.RxBytes > 0 || data.TxBytes > 0 {
		m.stats = &vpn.PeerStats{
			RxBytes:       data.RxBytes,
			TxBytes:       data.TxBytes,
			LastHandshake: time.Unix(data.Handshake, 0),
		}
	}
}

func (m *StatusModel) SetFromDaemonStatus(data *ipc.StatusData) {
	switch data.State {
	case "Connected":
		m.SetConnectedFromDaemon(data)
	case "Connecting":
		m.SetConnecting(data.Server, data.Country)
	case "Reconnecting":
		m.SetReconnecting()
	case "Disconnected":
		m.SetDisconnected()
	}
}

func (m *StatusModel) SetDaemonStats(rx, tx, handshake int64) {
	m.stats = &vpn.PeerStats{
		RxBytes:       rx,
		TxBytes:       tx,
		LastHandshake: time.Unix(handshake, 0),
	}
}

// SetDaemonRates records the daemon-computed live rates and latency. It is a
// sibling of SetDaemonStats (byte counters) so the existing callers and tests
// are untouched; both the poll (full StatusData) and the stats-update event
// (StatsUpdateData) carry these fields.
func (m *StatusModel) SetDaemonRates(rxRate, txRate, latencyMS int64) {
	m.rxRate = rxRate
	m.txRate = txRate
	m.latencyMS = latencyMS
}

// daemonStatsMsg carries async stats from the daemon.
type daemonStatsMsg struct {
	stats *ipc.StatusData
}

// pollDaemonStatsCmd returns a tea.Cmd that polls daemon stats without blocking.
func pollDaemonStatsCmd(dc *ipc.Client) tea.Cmd {
	return func() tea.Msg {
		status, err := dc.Status()
		if err != nil {
			return daemonStatsMsg{}
		}
		return daemonStatsMsg{stats: status}
	}
}

func TickCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func SpinnerTickCmd() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// UpdateDaemon handles updates when connected to daemon via IPC.
func (m StatusModel) UpdateDaemon(msg tea.Msg, dc *ipc.Client) (StatusModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "d":
			if m.state == "connected" || m.state == "reconnecting" {
				m.state = "disconnecting"
				return m, func() tea.Msg {
					dc.Disconnect()
					return DisconnectedMsg{}
				}
			}
			if m.state == "error" || m.state == "disconnected" {
				return m, func() tea.Msg { return DisconnectedMsg{} }
			}
		case "esc", "escape":
			if m.state == "error" || m.state == "disconnected" {
				return m, func() tea.Msg { return DisconnectedMsg{} }
			}
		}
	case daemonStatsMsg:
		if msg.stats != nil {
			m.SetDaemonStats(msg.stats.RxBytes, msg.stats.TxBytes, msg.stats.Handshake)
			m.SetDaemonRates(msg.stats.RxRate, msg.stats.TxRate, msg.stats.LatencyMS)
			// Keep the live rate numbers fresh every poll, but sample the
			// graph at a fixed cadence so overlapping tick loops can't push
			// multiple points per interval.
			if now := time.Now(); dueForSample(m.lastSampleAt, now) {
				m.hist.push(float64(m.rxRate), float64(m.txRate), float64(m.latencyMS))
				m.lastSampleAt = now
			}
			// The port mapping is acquired in the background and can lapse
			// mid-session, so it has to be refreshed on every poll rather
			// than sampled once at connect time.
			m.forwardedPort = msg.stats.ForwardedPort
			m.forwardedProto = msg.stats.ForwardedProto
			m.portForwardLocal = msg.stats.PortForwardLocal
			// Live-probed IPs: copy them only when the daemon actually reports
			// them (IPStats is set only by a current daemon that is connected).
			// Skipping the copy during a reconnect — when the poll carries no IP
			// data — keeps the last-good values rather than flashing "—" for a
			// frame; the daemon re-arms "checking…" and the next connected poll
			// brings it through. A version-skewed older daemon never sets IPStats,
			// so m.ipStats stays false and the rows stay hidden (see statsRows)
			// instead of showing permanent "—". The proxied-connection count is
			// live too, so always refresh it.
			if msg.stats.IPStats {
				m.ipStats = true
				m.vpnIP = msg.stats.VPNIP
				m.yourIP = msg.stats.YourIP
				m.yourIPPreConnect = msg.stats.YourIPPreConnect
				m.ipProbing = msg.stats.IPProbing
			}
			m.proxyActive = msg.stats.ProxyActive
		}
		return m, TickCmd()
	case tickMsg:
		if m.state == "connected" && dc != nil {
			// Poll daemon for stats asynchronously
			return m, pollDaemonStatsCmd(dc)
		}
		if m.state == "connecting" || m.state == "reconnecting" {
			m.spinnerIdx = (m.spinnerIdx + 1) % len(spinnerFrames)
			return m, SpinnerTickCmd()
		}
	}
	return m, nil
}

func (m StatusModel) Update(msg tea.Msg, conn *vpn.Connection) (StatusModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "d":
			if (m.state == "connected" || m.state == "reconnecting") && conn != nil {
				m.state = "disconnecting"
				return m, func() tea.Msg {
					conn.Disconnect()
					return DisconnectedMsg{}
				}
			}
			// On error/disconnected, "d" goes back to servers
			if m.state == "error" || m.state == "disconnected" {
				return m, func() tea.Msg { return DisconnectedMsg{} }
			}
		case "esc", "escape":
			// Esc on error/disconnected also goes back
			if m.state == "error" || m.state == "disconnected" {
				return m, func() tea.Msg { return DisconnectedMsg{} }
			}
		case "r":
			if m.state == "connected" && conn != nil {
				if stats, err := conn.Stats(); err == nil {
					m.stats = stats
				}
			}
		}
	case tickMsg:
		if m.state == "connected" && conn != nil {
			if stats, err := conn.Stats(); err == nil {
				m.stats = stats
			}
			// Standalone has no daemon-computed rates: derive them from the
			// byte-counter delta over real elapsed time and feed the graph.
			// Sample at a fixed cadence so overlapping tick loops can't reset
			// lastSampleAt mid-interval or push bogus ~0-rate deltas computed
			// over microsecond-apart ticks.
			if m.stats != nil {
				if now := time.Now(); dueForSample(m.lastSampleAt, now) {
					rx, tx := sampleStandalone(m.lastRx, m.lastTx, m.stats.RxBytes, m.stats.TxBytes, m.lastSampleAt, now)
					m.rxRate = int64(rx)
					m.txRate = int64(tx)
					m.lastRx, m.lastTx, m.lastSampleAt = m.stats.RxBytes, m.stats.TxBytes, now
					m.hist.push(rx, tx, 0) // no latency source in standalone → 0
				}
			}
			// Same reason as the daemon path above: the mapping arrives
			// after connect and can lapse, so re-read it every tick.
			info := conn.Info()
			m.forwardedPort = info.ForwardedPort
			m.forwardedProto = info.ForwardedProto
			m.portForwardLocal = info.PortForwardLocal
			return m, TickCmd()
		}
		if m.state == "connecting" || m.state == "reconnecting" {
			m.spinnerIdx = (m.spinnerIdx + 1) % len(spinnerFrames)
			return m, SpinnerTickCmd()
		}
	}
	return m, nil
}

// State reports the StatusModel's current state string (connected, error, ...).
func (m StatusModel) State() string { return m.state }

func (m StatusModel) View() string {
	switch m.state {
	case "connecting":
		return m.viewConnecting()
	case "connected":
		return m.viewConnected()
	case "reconnecting":
		return m.viewReconnecting()
	case "error":
		return m.viewError()
	case "disconnecting":
		return m.viewDisconnecting()
	default:
		return m.viewDisconnected()
	}
}

func (m StatusModel) viewConnecting() string {
	flag := countryFlag(m.country)
	spinner := StyleWarning.Render(spinnerFrames[m.spinnerIdx])
	content := lipgloss.JoinVertical(lipgloss.Left,
		StyleTitle.Render(spinner+" "+i18n.T("status.connecting")),
		"",
		kvRow(i18n.T("status.server"), fmt.Sprintf("%s %s", flag, m.serverName)),
		"",
		StyleDim.Render(i18n.T("status.establishing")),
	)
	box := StyleBox.Width(50).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

// viewConnectedCompact is the original single-column connected card. It is the
// fallback the dashboard drops to when the terminal is too small (see
// useCompactStatus) or the composed dashboard would overflow the height budget.
func (m StatusModel) viewConnectedCompact() string {
	flag := countryFlag(m.country)
	badge := StyleBadgeSuccess.Render(i18n.T("status.connected"))
	title := lipgloss.JoinHorizontal(lipgloss.Center, badge, "  ", m.serverName)
	duration := time.Since(m.connectedAt).Round(time.Second)

	modeKey := "settings.mode_tunnel"
	if m.mode == "proxy" {
		modeKey = "settings.mode_proxy"
	}

	rows := []string{
		title, "",
		kvRow(i18n.T("status.mode"), i18n.T(modeKey)),
		kvRow(i18n.T("status.server"), fmt.Sprintf("%s %s", flag, m.serverName)),
		kvRow(i18n.T("status.country"), fmt.Sprintf("%s %s", flag, m.country)),
		kvRow(i18n.T("status.server_ip"), m.info.ServerIP),
		kvRow(i18n.T("status.duration"), formatDuration(duration)),
	}

	if m.entryCountry != "" {
		rows = append(rows,
			kvRow(i18n.T("status.route"), fmt.Sprintf("%s %s -> %s %s",
				countryFlag(m.entryCountry), m.entryCountry,
				countryFlag(m.country), m.country)))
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
		rows = append(rows, "",
			StyleDim.Render(i18n.T("status.proxy")),
			kvRow(i18n.T("status.proxy_socks5"), m.proxySocks5),
		)
		if m.proxyHTTP != "" {
			rows = append(rows, kvRow(i18n.T("status.proxy_http"), m.proxyHTTP))
		}
		rows = append(rows,
			StyleDim.Render(i18n.T("status.proxy_hint", m.proxySocks5)),
			kvRow(i18n.T("status.killswitch"), i18n.T("status.killswitch_na")),
		)
	}

	if m.stats != nil {
		rows = append(rows, "",
			StyleDim.Render(i18n.T("status.traffic")),
			kvRow(i18n.T("status.upload"), formatBytes(m.stats.TxBytes)),
			kvRow(i18n.T("status.download"), formatBytes(m.stats.RxBytes)),
			kvRow(i18n.T("status.handshake"), m.stats.LastHandshake.Format("15:04:05")),
		)
	}

	if live := m.statsRows(); len(live) > 0 {
		rows = append(rows, "")
		rows = append(rows, live...)
	}

	content := lipgloss.JoinVertical(lipgloss.Left, rows...)
	box := StyleActiveBox.Width(50).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

func (m StatusModel) viewError() string {
	content := lipgloss.JoinVertical(lipgloss.Left,
		StyleError.Render(i18n.T("status.failed")), "",
		StyleNormal.Render(m.err.Error()),
	)
	box := StyleBox.Width(60).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

func (m StatusModel) viewReconnecting() string {
	flag := countryFlag(m.country)
	spinner := StyleWarning.Render(spinnerFrames[m.spinnerIdx])
	content := lipgloss.JoinVertical(lipgloss.Left,
		StyleWarning.Render(spinner+" "+i18n.T("status.reconnecting")),
		"",
		kvRow(i18n.T("status.server"), fmt.Sprintf("%s %s", flag, m.serverName)),
		"",
		StyleDim.Render(i18n.T("status.connection_lost")),
	)
	box := StyleBox.Width(50).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

func (m StatusModel) viewDisconnecting() string {
	content := lipgloss.JoinVertical(lipgloss.Left,
		StyleTitle.Render(i18n.T("status.disconnecting")), "",
		StyleDim.Render(i18n.T("status.tearing_down")),
	)
	box := StyleBox.Width(50).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

func (m StatusModel) viewDisconnected() string {
	content := lipgloss.JoinVertical(lipgloss.Left,
		StyleTitle.Render(i18n.T("status.not_connected")), "",
		StyleDim.Render(i18n.T("status.select_server")),
	)
	box := StyleBox.Width(50).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

// statsRows renders the live-stats rows (M3, §10): transfer rate, DNS-probe
// latency, the live VPN IP / Your IP pair and, in proxy mode, the
// proxied-connection count. The rate and latency rows are omitted while their
// value is unknown (zero) so an older daemon that never reports them leaves the
// view as it was; the two IP rows are always shown in the connected view so
// their "checking…"/"—" states render. Pure, so it is unit-tested directly.
func (m StatusModel) statsRows() []string {
	var rows []string
	if m.rxRate > 0 || m.txRate > 0 {
		rows = append(rows, kvRow(i18n.T("status.rate"),
			fmt.Sprintf("↑%s/s ↓%s/s", formatBytes(m.txRate), formatBytes(m.rxRate))))
	}
	if m.latencyMS > 0 {
		rows = append(rows, kvRow(i18n.T("status.latency"), fmt.Sprintf("%d ms", m.latencyMS)))
	}
	if m.fromDaemon && m.ipStats {
		// Live-probed IPs exist only in daemon mode (the daemon runs the probes),
		// and only on a daemon that reports them (m.ipStats) — standalone has no
		// probe source and an older daemon sends no IP fields, so in both cases
		// omit the rows rather than show permanent placeholders.
		rows = append(rows,
			kvRow(i18n.T("status.vpn_ip"), ipRowValue(m.vpnIP, false, m.ipProbing)),
			kvRow(i18n.T("status.your_ip"), ipRowValue(m.yourIP, m.yourIPPreConnect, m.ipProbing)),
		)
	}
	if m.mode == "proxy" {
		rows = append(rows, kvRow(i18n.T("status.proxy_active"), fmt.Sprintf("%d", m.proxyActive)))
	}
	return rows
}

// statusLabelKeys are every label kvRow is given, so the label column can
// be as wide as the longest one in the current language. A fixed width
// wrapped German's "Portweiterleitung" onto a second line.
var statusLabelKeys = []string{
	"status.server", "status.country", "status.server_ip", "status.duration",
	"status.route", "status.port_forward", "status.upload", "status.download",
	"status.handshake", "status.rate", "status.latency", "status.vpn_ip", "status.your_ip",
	"status.proxy_active",
}

func kvRow(label, value string) string {
	width := StyleLabel.GetWidth()
	for _, k := range statusLabelKeys {
		if w := lipgloss.Width(i18n.T(k)) + 1; w > width {
			width = w
		}
	}
	return StyleLabel.Width(width).Render(label) + StyleValue.Render("  "+value)
}

// ipRowValue formats a live-probed IP cell: the value, or "checking…" while the
// initial probe is in flight, or "—" once a probe has returned empty/failed.
// preConnect appends a dim "(before connect)" marker (tunnel-mode Your IP).
func ipRowValue(ip string, preConnect, probing bool) string {
	if ip == "" {
		if probing {
			return StyleDim.Render(i18n.T("status.ip_checking"))
		}
		return StyleDim.Render("—")
	}
	if preConnect {
		return ip + " " + StyleDim.Render("("+i18n.T("status.ip_before_connect")+")")
	}
	return ip
}

func formatDuration(d time.Duration) string {
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func formatBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
