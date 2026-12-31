package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/network"
	"github.com/YourDoritos/pvpn/internal/profile"
	"github.com/YourDoritos/pvpn/internal/vpn"
)

// Daemon is the privileged VPN service.
type Daemon struct {
	mu sync.RWMutex

	// connectMu serializes doConnect so two overlapping connect requests
	// cannot race each other into an inconsistent state (F-11 regression
	// guard). Without this, a second connect arriving while the first is
	// still setting up the tunnel can stomp the first attempt's partial
	// state and leave the daemon believing it's connected while the kill
	// switch table is missing (verified reproducible pre-v0.2.1). d.mu
	// (the data RWMutex) is deliberately NOT held for the full connect
	// because cmdStatus acquires d.mu.RLock and must stay responsive.
	connectMu sync.Mutex

	// initSessionMu gates retries of initSession from the wake / network
	// change handlers. If the boot-time initSession failed (e.g. WiFi
	// not yet up, DNS not ready) the daemon would otherwise stay without
	// a server list until restart. TryLock ensures back-to-back wake +
	// netmon events don't pile up multiple in-flight retries.
	initSessionMu sync.Mutex

	// cfgMu guards all access to *cfg. Config.Reload() does a whole-struct
	// overwrite (*c = *fresh); without this a TUI settings Reload racing a
	// background connect or the stats broadcaster is a torn read of the config
	// struct. Reads go through cfgSnapshot (RLock, value copy — safe because
	// Config's mutators always reassign slice fields, never mutate backing in
	// place), the reload/modify clusters through withConfig (Lock). cfgMu is a
	// leaf: never acquire d.mu or connectMu while holding it.
	cfgMu  sync.RWMutex
	cfg    *config.Config
	client *api.Client
	store  *api.SessionStore
	conn   *vpn.Connection

	vpnInfo    *api.VPNInfoResponse
	serverList []api.LogicalServer

	// Connected IPC clients for push events
	clients   map[*ipc.Conn]struct{}
	clientsMu sync.RWMutex

	sessionReady chan struct{} // closed when initSession completes

	// initBackoff / initNextAttempt pace retryInitSessionIfStuck. Without
	// them, every netlink event (WiFi roam, DHCP renew, IPv6 RA, carrier
	// flap, veth churn) re-ran a full session init for as long as the
	// server list stayed empty — and a rate-limited GetServers guarantees
	// it stays empty, so the failure fed itself. Measured at ~0.7 req/s
	// sustained, which keeps a Proton rate-limit window open forever.
	// Guarded by mu.
	initBackoff     time.Duration
	initNextAttempt time.Time

	// serverCache persists the logical server list across restarts. Set
	// in Run; nil in tests, which keeps them independent of on-disk
	// state.
	serverCache *api.ServerCache

	// Live stats (M3), guarded by mu. rates averages the byte-rate of
	// successive Stats() samples; latencyMS is the most recent DNS-probe
	// RTT. Both are reset at the top of doConnect for a new connection.
	rates     rateTracker
	latencyMS int64

	// Live-probed IPs (guarded by mu). yourIP is the real address (direct
	// path, or the pre-connect capture in tunnel mode); vpnIP is the observed
	// egress. yourIPPreConnect marks yourIP as a pre-connect snapshot.
	// ipProbing is true from connect until the first probe returns (drives
	// the "checking…" state). All reset at the top of doConnect.
	yourIP           string
	vpnIP            string
	yourIPPreConnect bool
	ipProbing        bool

	// Test seams: when non-nil, used instead of the real Proton location
	// probes / connection state so unit tests never hit the network and can
	// drive a connection to StateConnected without a real Connect().
	locate       func(ctx context.Context) (string, error)                       // direct GetLocation → IP
	locateVia    func(ctx context.Context, conn *vpn.Connection) (string, error) // netstack GetLocationVia → IP
	stateOf      func(conn *vpn.Connection) vpn.State                            // conn.State() override
	refreshConns func()                                                          // CloseIdleConnections override

	listener net.Listener
	sleepMon netEvents
	netMon   netEvents
	ctx      context.Context
	cancel   context.CancelFunc
}

// New creates a new daemon instance.
func New(cfg *config.Config, client *api.Client, store *api.SessionStore) *Daemon {
	ctx, cancel := context.WithCancel(context.Background())
	return &Daemon{
		cfg:          cfg,
		client:       client,
		store:        store,
		clients:      make(map[*ipc.Conn]struct{}),
		sessionReady: make(chan struct{}),
		ctx:          ctx,
		cancel:       cancel,
		// Never a nil interface: Stop() may run before Run() starts the
		// real monitors (e.g. a signal during early startup).
		sleepMon: noopEvents{},
		netMon:   noopEvents{},
	}
}

// Run starts the daemon: IPC listener + optional auto-connect.
func (d *Daemon) Run(socketPath string) error {
	// Ensure socket directory exists
	if err := os.MkdirAll(filepath.Dir(socketPath), 0755); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	// Remove stale socket
	os.Remove(socketPath)

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", socketPath, err)
	}
	d.listener = ln

	// Restrict socket to root + members of the pvpn group. If the group
	// doesn't exist (fresh install without the group, dev/test loops),
	// fall back to root-only (0600) — daemon still works, but only root
	// can talk to it until the group is created.
	if grp, err := user.LookupGroup(config.SocketGroup); err == nil {
		gid, convErr := strconv.Atoi(grp.Gid)
		if convErr != nil {
			log.Printf("warning: parse pvpn gid %q: %v — falling back to root-only socket", grp.Gid, convErr)
			os.Chmod(socketPath, 0600)
		} else if err := os.Chown(socketPath, 0, gid); err != nil {
			log.Printf("warning: chown socket to root:%s: %v — falling back to root-only", config.SocketGroup, err)
			os.Chmod(socketPath, 0600)
		} else {
			os.Chmod(socketPath, 0660)
		}
	} else {
		log.Printf("warning: group %q not found — IPC socket restricted to root. Create the group and add your user to enable unprivileged clients.", config.SocketGroup)
		os.Chmod(socketPath, 0600)
	}

	log.Printf("Daemon listening on %s", socketPath)

	// Surface any profiles skipped at load (D12): a malformed [[profile]]
	// is skipped-with-warning, never a startup failure, so the only place
	// the user learns about it is the daemon log.
	logProfileWarnings(d.cfgSnapshot().ProfileWarnings)

	// Pin the API client's resolver to the IPs written on the last
	// successful connect. At boot, the preboot kill switch blocks DNS
	// egress, so the first API call would fail without this — see
	// internal/vpn/preboot.go and api.Client.SetPinnedAPIIPs.
	if pinned := vpn.LoadPinnedAPIIPs(); len(pinned) > 0 {
		d.client.SetPinnedAPIIPs(pinned)
		// Report the real per-OS path (DataDir differs on macOS vs Linux);
		// the literal Linux path here used to mislead macOS logs.
		log.Printf("Pinned %d Proton API IP(s) from %s", len(pinned), filepath.Join(config.DataDir(), "api-ips.txt"))
	}

	// Clean up any stale VPN state from a previous daemon instance
	vpn.ForceCleanup()

	// Re-apply a persisted kill switch (macOS boot marker). No-op on Linux,
	// where the systemd preboot unit owns boot-time re-apply.
	vpn.ReapplyKillSwitchIfPersisted()

	// Monitor system suspend/resume to trigger VPN reconnection on wake
	d.sleepMon = newSleepMonitor(d.onSystemWake)

	// Monitor network link and address changes so a pulled cable /
	// WiFi switch / DHCP renew triggers a reconnect check within
	// ~500ms instead of waiting for the next WireGuard handshake
	// poll (F-12 fix).
	d.netMon = newNetworkMonitor(d.onNetworkChange)

	// Seed the server list from disk before anything else. /vpn/v1/logicals
	// is the heaviest and most rate-limited call the client makes, and a
	// daemon that starts with an empty list is the exact condition that
	// used to drive retryInitSessionIfStuck on every netlink event. With
	// a cache we start usable — and stay usable if the API is unreachable.
	d.serverCache = api.NewServerCache(config.ServerCacheFile())
	if servers, age, err := d.serverCache.Load(); err != nil {
		log.Printf("Server cache unusable (will refetch): %v", err)
	} else if len(servers) > 0 {
		d.mu.Lock()
		d.serverList = servers
		d.mu.Unlock()
		log.Printf("Loaded %d servers from cache (age %s)", len(servers), age.Round(time.Minute))
	}

	// Try to restore session and load servers in background. This holds
	// initSessionMu so a netlink event arriving mid-fetch cannot start a
	// second, concurrent full init (which used to fetch the whole 18k
	// server list twice within the same second).
	go func() {
		d.initSessionMu.Lock()
		defer d.initSessionMu.Unlock()
		d.noteInitResult(d.initSession())
	}()

	// Auto-connect if configured
	go d.autoConnect()

	// Accept IPC clients
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-d.ctx.Done():
				return nil
			default:
				log.Printf("Accept error: %v", err)
				continue
			}
		}
		go d.handleClient(ipc.NewConn(conn))
	}
}

// Stop shuts down the daemon.
// gracefulStopTimeout bounds each wedge-prone step of Stop (stopping the
// monitors, and the best-effort VPN teardown). A monitor goroutine stuck
// mid-callback (observed on-device when network events thrash), or a Local Agent
// close over a dead tunnel, must never delay shutdown.
const gracefulStopTimeout = 5 * time.Second

// runBounded runs fn in a goroutine and waits up to d for it to return. It
// reports true if fn finished in time, false if it timed out; a timed-out fn is
// left running (abandoned), which is acceptable during shutdown — the process
// exits moments later. Split out so the bound is unit-tested without a daemon.
func runBounded(d time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func (d *Daemon) Stop() {
	// Restore the host network FIRST — before cancelling the daemon context,
	// which prompts go-vpn-lib's Local Agent to close its TLS connection through
	// cgo. Over a wedged tunnel (e.g. after a sleep/wake thrash) that close can
	// crash the whole process, and a crash in any goroutine takes down the
	// program — so if we tore down first, shutdown could exit with the pf kill
	// switch still loaded and the host network stranded until a reboot. That was
	// observed on-device repeatedly: the fix is this ordering. Flushing the kill
	// switch and reverting routes/DNS up front means the network is back no
	// matter what the teardown below does. ForceCleanup leaves the pf anchor up
	// while the marker is present (fail closed) and removes the routes + DNS
	// keys; ShutdownKillSwitch then flushes the anchor and clears the marker
	// unconditionally (covering a switch re-applied at start, owned by no
	// Connection). Both are fast, non-blocking exec/syscalls. No-op on Linux.
	vpn.ForceCleanup()
	vpn.ShutdownKillSwitch()
	log.Printf("shutdown: host network restored")

	d.cancel()

	// Stop the monitors (bounded — a wake/net-change callback stuck mid-flight
	// can wedge monitor.Stop's wg.Wait).
	runBounded(gracefulStopTimeout, func() {
		d.sleepMon.Stop()
		d.netMon.Stop()
		if d.listener != nil {
			d.listener.Close()
		}
	})

	// Graceful VPN teardown, best effort: bounded (a Local Agent close over a
	// dead tunnel can hang) and panic-guarded. The network is already restored,
	// so if this hangs or panics the host stays online; on a healthy tunnel it
	// closes the Local Agent and WireGuard device cleanly. A cgo crash here can
	// still abort the process, but only after the network is already back.
	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()
	if conn != nil {
		runBounded(gracefulStopTimeout, func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("shutdown: VPN teardown panicked (network already restored): %v", r)
				}
			}()
			conn.Disconnect()
		})
	}
}

func (d *Daemon) signalSessionReady() {
	select {
	case <-d.sessionReady:
		// already closed
	default:
		close(d.sessionReady)
	}
}

// initSession validates the saved session and loads the server list.
// Returns the error that left the daemon without a server list, or nil
// on full success. Callers must pass the result to noteInitResult so the
// retry pacing stays correct.
func (d *Daemon) initSession() error {
	defer d.signalSessionReady()

	if !d.client.IsAuthenticated() {
		return nil
	}
	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()

	info, err := d.client.GetVPNInfo(ctx)
	if err != nil {
		// Only clear the session for permanent auth errors (revoked token,
		// disabled account, etc.). Transient errors (network timeout, DNS
		// not ready at boot, API hiccup) should NOT destroy the session —
		// the tokens may still be perfectly valid.
		if api.IsAuthError(err) {
			log.Printf("Session invalid (auth error): %v", err)
			d.client.SetSession("", "", "")
		} else {
			log.Printf("Session validation failed (transient, keeping session): %v", err)
		}
		return err
	}
	d.mu.Lock()
	d.vpnInfo = info
	d.mu.Unlock()
	log.Printf("Session restored: %s (tier %d)", info.VPN.PlanTitle, info.VPN.MaxTier)

	// Load server list. A cache entry that is still fresh spares us the
	// multi-megabyte fetch entirely.
	if d.serverCache != nil {
		if cached, age, cacheErr := d.serverCache.Load(); cacheErr == nil && api.Fresh(age) {
			d.mu.Lock()
			d.serverList = cached
			d.mu.Unlock()
			log.Printf("Server list still fresh (age %s), skipping fetch", age.Round(time.Minute))
			return nil
		}
	}

	servers, err := d.client.GetServers(ctx)
	if err != nil {
		// A stale cache beats no list at all: it keeps the daemon
		// connectable and, critically, stops retryInitSessionIfStuck
		// from firing on every netlink event for the rest of the session.
		d.mu.RLock()
		haveList := len(d.serverList) > 0
		d.mu.RUnlock()
		if haveList {
			log.Printf("Server refresh failed, keeping cached list: %v", err)
			return nil
		}
		log.Printf("Failed to load servers: %v", err)
		return err
	}
	d.mu.Lock()
	d.serverList = servers.LogicalServers
	d.mu.Unlock()
	log.Printf("Loaded %d servers", len(servers.LogicalServers))

	if d.serverCache != nil {
		if err := d.serverCache.Save(servers.LogicalServers); err != nil {
			log.Printf("Warning: could not cache server list: %v", err)
		}
	}
	return nil
}

// Retry pacing for a session init that left us without a server list.
const (
	minInitRetry = 30 * time.Second
	maxInitRetry = 30 * time.Minute
)

// noteInitResult records the outcome of an initSession attempt and sets
// the earliest time the next one may run. On success the pacing resets.
// On a rate-limit error we wait out whatever the API asked for rather
// than applying our own (usually shorter) backoff.
func (d *Daemon) noteInitResult(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err == nil {
		d.initBackoff = 0
		d.initNextAttempt = time.Time{}
		return
	}

	wait := d.initBackoff * 2
	if wait < minInitRetry {
		wait = minInitRetry
	}
	if wait > maxInitRetry {
		wait = maxInitRetry
	}

	// Honor the server's own cooldown when it is longer than ours.
	if api.IsRateLimit(err) {
		if ra := api.RetryAfter(err); ra > wait {
			wait = ra
		}
		log.Printf("Session init rate-limited; next attempt in %s", wait.Round(time.Second))
	}

	d.initBackoff = wait
	d.initNextAttempt = time.Now().Add(wait)
}

// cfgSnapshot returns a consistent copy of the config under the read lock. The
// copy is shallow, which is safe: Config's mutators (Reload, AddHistory, Save)
// reassign slice fields wholesale rather than mutating their backing arrays in
// place, so a snapshot never shares mutable memory with a later writer.
func (d *Daemon) cfgSnapshot() config.Config {
	d.cfgMu.RLock()
	defer d.cfgMu.RUnlock()
	return *d.cfg
}

// withConfig runs fn with the config under the write lock, for the
// reload/modify/save clusters that must be atomic against readers and against
// each other. fn must not acquire d.mu or connectMu (cfgMu is a leaf lock).
func (d *Daemon) withConfig(fn func(*config.Config)) {
	d.cfgMu.Lock()
	defer d.cfgMu.Unlock()
	fn(d.cfg)
}

func (d *Daemon) autoConnect() {
	if !d.cfgSnapshot().Connection.AutoConnect {
		return
	}
	// Wait for session init to finish (no fixed timeout — just wait for the signal)
	select {
	case <-d.sessionReady:
	case <-d.ctx.Done():
		return
	}
	d.doAutoConnect()
}

// doAutoConnect runs the auto-connect logic assuming session init has
// already completed. Split from autoConnect so a successful late
// initSession recovery (see retryInitSessionIfStuck) can re-trigger
// it without waiting on sessionReady, which is already closed.
func (d *Daemon) doAutoConnect() {
	d.mu.RLock()
	authenticated := d.client.IsAuthenticated()
	servers := d.serverList
	conn := d.conn
	d.mu.RUnlock()

	if !authenticated || len(servers) == 0 || conn != nil {
		return
	}

	cfg := d.cfgSnapshot()

	// A configured auto-connect profile takes precedence over the smart
	// last-country heuristic. Resolve it through the same profile path a
	// manual `connect --profile` uses, so overrides apply identically.
	if name := cfg.Connection.AutoConnectProfile; name != "" {
		server, protocol, mode, ov, err := d.resolveProfileConnect(name, "")
		if err != nil {
			log.Printf("Auto-connect profile %q: %v", name, err)
			return
		}
		log.Printf("Auto-connecting to profile %q -> %s (%s)...", name, server.Name, server.ExitCountry)
		if err := d.doConnect(server, protocol, mode, ov); err != nil {
			log.Printf("Auto-connect failed: %v", err)
		}
		return
	}

	// Smart auto-connect: use last country + saved filters to find best server
	filter := api.ServerFilter{
		OnlineOnly: true,
		Country:    cfg.Server.LastCountry,
		Tor:        cfg.Server.FilterTor,
		Streaming:  cfg.Server.FilterStreaming,
		SecureCore: cfg.Server.FilterSecureCore,
		P2P:        cfg.Server.FilterP2P,
	}
	server := api.FindFastestServer(servers, filter, d.userTier())

	// Fallback: try without filters, then without country
	if server == nil {
		filter.Tor = false
		filter.Streaming = false
		filter.SecureCore = false
		filter.P2P = false
		server = api.FindFastestServer(servers, filter, d.userTier())
	}
	if server == nil {
		filter.Country = ""
		server = api.FindFastestServer(servers, filter, d.userTier())
	}
	if server == nil {
		log.Printf("Auto-connect: no suitable server found")
		return
	}

	log.Printf("Auto-connecting to %s (%s)...", server.Name, server.ExitCountry)
	if err := d.doConnect(server, cfg.Connection.Protocol, cfg.Connection.Mode, nil); err != nil {
		log.Printf("Auto-connect failed: %v", err)
	}
}

func (d *Daemon) handleClient(c *ipc.Conn) {
	// Register for push events
	d.clientsMu.Lock()
	d.clients[c] = struct{}{}
	d.clientsMu.Unlock()

	defer func() {
		d.clientsMu.Lock()
		delete(d.clients, c)
		d.clientsMu.Unlock()
		c.Close()
	}()

	for {
		var req ipc.Request
		if err := ipc.ReadJSON(c.Reader, &req); err != nil {
			return // client disconnected
		}

		resp := d.handleCommand(&req, c)
		if err := c.SendResponse(resp); err != nil {
			return
		}
	}
}

func (d *Daemon) handleCommand(req *ipc.Request, c *ipc.Conn) *ipc.Response {
	switch req.Command {
	case "status":
		return d.cmdStatus()
	case "connect":
		return d.cmdConnect(req.Params)
	case "disconnect":
		return d.cmdDisconnect()
	case "login":
		return d.cmdLogin(req.Params)
	case "servers":
		return d.cmdServers()
	case "settings":
		return d.cmdSettings(req.Params)
	case "logout":
		return d.cmdLogout()
	default:
		return &ipc.Response{OK: false, Error: fmt.Sprintf("unknown command: %s", req.Command)}
	}
}

func (d *Daemon) cmdStatus() *ipc.Response {
	d.mu.RLock()
	conn := d.conn
	authenticated := d.client.IsAuthenticated()
	d.mu.RUnlock()

	data := ipc.StatusData{State: "disconnected"}

	if !authenticated {
		data.State = "not_authenticated"
		return &ipc.Response{OK: true, Data: ipc.MarshalData(data)}
	}

	data.Username = d.client.LoginEmail()
	d.mu.RLock()
	if d.vpnInfo != nil {
		data.PlanName = d.vpnInfo.VPN.PlanTitle
	}
	d.mu.RUnlock()

	if conn != nil {
		info := conn.Info()
		data.State = info.State.String()
		data.Server = info.ServerName
		data.ServerIP = info.ServerIP
		data.Country = info.ServerCountry
		data.EntryCountry = info.EntryCountry
		if info.State == vpn.StateConnected {
			data.Duration = int64(time.Since(info.ConnectedAt).Seconds())
			if stats, err := conn.Stats(); err == nil {
				data.RxBytes = stats.RxBytes
				data.TxBytes = stats.TxBytes
				data.Handshake = stats.LastHandshake.Unix()
			}
			// info was taken from conn.Info() above and already carries
			// both fields live; re-fetching would take the lock twice
			// more and could tear across a mapping lapsing.
			data.ForwardedPort = info.ForwardedPort
			data.ForwardedProto = info.ForwardedProto
			data.PortForwardLocal = info.PortForwardLocal
		}
		// Use the conn snapshot taken above, not d.conn: a concurrent
		// cmdDisconnect can nil d.conn between the snapshot and here, and this
		// handler runs on its own goroutine with no panic recovery, so
		// re-reading d.conn.Protocol() would crash the daemon.
		data.Protocol = conn.Protocol()
		data.Mode = conn.Mode()
		if data.Mode == "proxy" {
			data.ProxySOCKS5, data.ProxyHTTP = conn.ProxyAddrs()
		}
		// Live stats (M3): rates/latency come from daemon-side tracking;
		// exit IP from the connected server; proxied-connection count only
		// in proxy mode. Populated only when fully connected.
		if info.State == vpn.StateConnected {
			proxyActive := 0
			if data.Mode == "proxy" {
				proxyActive = conn.ProxyActiveConns()
			}
			d.fillLiveStats(&data, info.ExitIP, proxyActive)
		}
	}

	return &ipc.Response{OK: true, Data: ipc.MarshalData(data)}
}

// fillLiveStats populates the M3 live-stats fields on data. rx/tx rates and the
// latency RTT are read from the daemon's own tracking (guarded by mu); the exit
// IP and proxied-connection count are gathered by the caller. ProxyActive is
// only meaningful in proxy mode. Pure wrt the connection, so it is unit-testable
// without a live tunnel.
func (d *Daemon) fillLiveStats(data *ipc.StatusData, exitIP string, proxyActive int) {
	d.mu.RLock()
	rx, tx := d.rates.Rates()
	lat := d.latencyMS
	yourIP := d.yourIP
	vpnIP := d.vpnIP
	preConnect := d.yourIPPreConnect
	probing := d.ipProbing
	d.mu.RUnlock()

	data.RxRate = rx
	data.TxRate = tx
	data.LatencyMS = lat
	data.ExitIP = exitIP // kept for back-compat; no longer rendered
	data.YourIP = yourIP
	data.VPNIP = vpnIP
	data.YourIPPreConnect = preConnect
	data.IPProbing = probing
	data.IPStats = true // this daemon supports the live-probed IP rows
	if data.Mode == "proxy" {
		data.ProxyActive = proxyActive
	}
}

// captureYourIPPreConnect records the real IP before connect (tunnel mode's only
// chance, since its kill switch later blocks the direct path). Called inline from
// doConnect while the direct path is open; only sets yourIP while it is still
// empty. The "(before connect)" marker is set only in tunnel mode — in proxy mode
// host traffic stays direct, so the value is the live real IP (and the
// post-connect probe refreshes it), with no marker.
func (d *Daemon) captureYourIPPreConnect(mode string) {
	ctx, cancel := context.WithTimeout(d.ctx, ipPreConnectTimeout)
	defer cancel()
	ip, err := d.locateIP(ctx)
	if err != nil || ip == "" {
		return
	}
	d.mu.Lock()
	if d.yourIP == "" {
		d.yourIP = ip
		d.yourIPPreConnect = mode != "proxy"
	}
	d.mu.Unlock()
}

func (d *Daemon) cmdConnect(params json.RawMessage) *ipc.Response {
	var p ipc.ConnectParams
	if err := json.Unmarshal(params, &p); err != nil {
		return &ipc.Response{OK: false, Error: fmt.Sprintf("invalid params: %v", err)}
	}

	d.mu.RLock()
	servers := d.serverList
	d.mu.RUnlock()

	if len(servers) == 0 {
		return &ipc.Response{OK: false, Error: "no servers loaded (not authenticated?)"}
	}

	var (
		server   *api.LogicalServer
		protocol string
		mode     string
		ov       *featureOverride
	)

	if p.Profile != "" {
		// Profile path: resolve the named profile to a server + effective
		// protocol/mode + per-connect overrides. Errors (unknown name,
		// needs-paid, no-match/offline) reach the client synchronously.
		var err error
		server, protocol, mode, ov, err = d.buildProfileConnect(p)
		if err != nil {
			return &ipc.Response{OK: false, Error: err.Error()}
		}
	} else {
		// Find the requested server
		if p.Server == "fastest" || p.Server == "" {
			server = api.FindFastestServer(servers, api.ServerFilter{OnlineOnly: true}, d.userTier())
		} else {
			server = api.FindServerByName(servers, p.Server)
			if server == nil {
				// Try as country code
				server = api.FindFastestServer(servers, api.ServerFilter{
					Country: p.Server, OnlineOnly: true,
				}, d.userTier())
			}
		}

		if server == nil {
			return &ipc.Response{OK: false, Error: fmt.Sprintf("server not found: %s", p.Server)}
		}

		cfg := d.cfgSnapshot()
		protocol = p.Protocol
		if protocol == "" {
			protocol = cfg.Connection.Protocol
		}
		mode = resolveMode(p.Mode, cfg.Connection.Mode)
	}

	// Connect in background, return immediately. The doConnect context
	// is derived from d.ctx so daemon shutdown cancels it, and capped
	// at connectTimeout so a stuck attempt doesn't hang forever.
	log.Printf("Connecting to %s (%s)...", server.Name, server.ExitCountry)
	go func() {
		if err := d.doConnect(server, protocol, mode, ov); err != nil {
			log.Printf("Connect failed: %v", err)
			d.broadcast(&ipc.Event{
				Type: "state-changed",
				Data: ipc.MarshalData(ipc.StateChangedData{
					State: "error",
					Error: err.Error(),
				}),
			})
		}
	}()

	return &ipc.Response{OK: true}
}

// resolveMode returns the connect-request mode if set, else the configured one.
func resolveMode(paramMode, cfgMode string) string {
	if paramMode != "" {
		return paramMode
	}
	return cfgMode
}

// firstNonEmpty returns the first non-empty string, or "" if all are empty.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// featureOverride holds the profile fields that override the globals for one
// connect. A nil pointer / "" means "inherit"; a nil *featureOverride means no
// profile was requested (the existing non-profile path).
type featureOverride struct {
	protocol  string
	mode      string
	netshield *int
	portFwd   *bool
	killSw    *bool
}

// buildProfileConnect reloads config (to pick up TUI edits, mirroring the
// fresh-config contract the rest of the connect path relies on) and resolves
// the requested profile to a server + effective protocol/mode + overrides.
func (d *Daemon) buildProfileConnect(p ipc.ConnectParams) (*api.LogicalServer, string, string, *featureOverride, error) {
	var warnings []config.ProfileWarning
	d.withConfig(func(c *config.Config) {
		c.Reload()
		warnings = c.ProfileWarnings
	})
	logProfileWarnings(warnings)
	return d.resolveProfileConnect(p.Profile, p.Mode)
}

// resolveProfileConnect finds the profile named name (case-insensitive) in the
// current config, resolves it to a server for the user's tier, and derives the
// effective protocol/mode plus the per-connect override. It does NOT reload
// (buildProfileConnect does), which keeps it unit-testable without disk state.
//
// Resolution precedence: profile mode wins, then the request's --mode, then the
// configured mode; protocol is the profile's, else the configured one.
func (d *Daemon) resolveProfileConnect(name, reqMode string) (*api.LogicalServer, string, string, *featureOverride, error) {
	prof, ok := d.findProfile(name)
	if !ok {
		return nil, "", "", nil, fmt.Errorf("unknown profile %q (available: %s)", name, d.profileNames())
	}

	d.mu.RLock()
	servers := d.serverList
	tier := 0
	if d.vpnInfo != nil {
		tier = d.vpnInfo.VPN.MaxTier
	}
	d.mu.RUnlock()

	server, err := profile.Resolve(servers, prof, tier)
	if err != nil {
		// Return the resolver's error verbatim so §12 messaging (needs-paid,
		// no-match, offline) and errors.Is(ErrNeedsPaid) are preserved.
		return nil, "", "", nil, err
	}

	cfg := d.cfgSnapshot()
	protocol := firstNonEmpty(prof.Protocol, cfg.Connection.Protocol)
	mode := resolveMode(prof.Mode, resolveMode(reqMode, cfg.Connection.Mode))
	ov := &featureOverride{
		protocol:  prof.Protocol,
		mode:      prof.Mode,
		netshield: prof.Netshield,
		portFwd:   prof.PortForwarding,
		killSw:    prof.Killswitch,
	}
	return server, protocol, mode, ov, nil
}

// findProfile returns the profile named name (case-insensitive) from the
// current config.
func (d *Daemon) findProfile(name string) (config.ProfileConfig, bool) {
	cfg := d.cfgSnapshot()
	for _, p := range cfg.Profiles {
		if strings.EqualFold(p.Name, name) {
			return p, true
		}
	}
	return config.ProfileConfig{}, false
}

// profileNames lists the configured profile names for an error message, or
// "none" when there are no profiles.
func (d *Daemon) profileNames() string {
	cfg := d.cfgSnapshot()
	if len(cfg.Profiles) == 0 {
		return "none"
	}
	names := make([]string, 0, len(cfg.Profiles))
	for _, p := range cfg.Profiles {
		names = append(names, p.Name)
	}
	return strings.Join(names, ", ")
}

// effectiveFeatures builds the per-connect CertificateFeatures and kill-switch
// flag from the (already-reloaded) config, applying profile overrides, then
// forcing the kill switch off in proxy mode (there is no host kill switch
// there). With ov == nil and a non-proxy mode this is byte-identical to the
// pre-M3 inline construction — the zero-regression guarantee.
func (d *Daemon) effectiveFeatures(mode string, ov *featureOverride) (api.CertificateFeatures, bool) {
	cfg := d.cfgSnapshot()
	cf := api.CertificateFeatures{
		NetShieldLevel: cfg.Features.NetShield,
		SplitTCP:       cfg.Features.VPNAccelerator,
		RandomNAT:      !cfg.Features.ModerateNAT,
		PortForwarding: cfg.Features.PortForwarding,
	}
	killSwitch := cfg.Connection.KillSwitch
	applyOverride(&cf, &killSwitch, ov)
	if mode == "proxy" {
		killSwitch = false
	}
	return cf, killSwitch
}

// applyOverride applies a profile's set override fields onto the cert features
// and kill-switch flag. A nil override is a no-op (the non-profile path).
func applyOverride(cf *api.CertificateFeatures, killSwitch *bool, ov *featureOverride) {
	if ov == nil {
		return
	}
	if ov.netshield != nil {
		cf.NetShieldLevel = *ov.netshield
	}
	if ov.portFwd != nil {
		cf.PortForwarding = *ov.portFwd
	}
	if ov.killSw != nil {
		*killSwitch = *ov.killSw
	}
}

// logProfileWarnings logs each skipped-with-warning profile (D12). No-op when
// there are none.
func logProfileWarnings(warnings []config.ProfileWarning) {
	for _, w := range warnings {
		if w.Key != "" {
			log.Printf("Profile %q skipped (%s: key %q)", w.Profile, w.Reason, w.Key)
		} else {
			log.Printf("Profile %q skipped (%s)", w.Profile, w.Reason)
		}
	}
}

// doConnect establishes the connection in the background. ov carries a
// profile's per-connect feature overrides; ov == nil is the non-profile path
// and behaves exactly as before M3.
func (d *Daemon) doConnect(server *api.LogicalServer, protocol, mode string, ov *featureOverride) error {
	// Serialize concurrent connect requests so two overlapping connects
	// can't race (F-11). cmdStatus uses d.mu.RLock, so we can't hold
	// the data lock for the ~3-second connect — this dedicated mutex is
	// the minimum needed to make connect a critical section.
	d.connectMu.Lock()
	defer d.connectMu.Unlock()

	d.mu.Lock()
	// Disconnect existing if any
	if d.conn != nil {
		d.conn.Disconnect()
		d.conn = nil
	}
	// New connection: clear carried-over live stats so rates/latency start
	// fresh rather than reflecting the previous session.
	d.rates.Reset()
	d.latencyMS = 0
	d.yourIP = ""
	d.vpnIP = ""
	d.yourIPPreConnect = false
	d.ipProbing = true // first probe will clear this
	d.mu.Unlock()

	// Reload config so we pick up any settings the TUI changed
	// (kill switch, netshield, etc.) since the daemon started.
	d.withConfig(func(c *config.Config) { c.Reload() })

	// Cap the initial connect attempt so a stuck handshake or hung
	// TLS dial can't wedge the daemon forever. Derived from d.ctx so
	// daemon shutdown still cancels mid-connect.
	ctx, cancel := context.WithTimeout(d.ctx, 2*time.Minute)
	defer cancel()

	// Proxy mode sets no host DNS (the netstack tunnel resolves in-process),
	// so there is no host backend to detect; the connection never uses it.
	var err error
	var dnsBackend network.DNSBackend
	if mode != "proxy" {
		dnsBackend, err = network.DetectBackend()
		if err != nil {
			return fmt.Errorf("detect network backend: %w", err)
		}
	}

	kp, err := api.GenerateKeyPair()
	if err != nil {
		return fmt.Errorf("generate keys: %w", err)
	}

	// Build the per-connect cert features and kill-switch flag from the
	// reloaded config, applying any profile overrides. With ov == nil (no
	// profile) and a non-proxy mode this is byte-identical to the pre-M3
	// construction — the non-profile path is unchanged.
	certFeatures, killSwitch := d.effectiveFeatures(mode, ov)

	// Wait for the physical network's default route before firing the cert
	// request. Right after a suspend/resume the WiFi link often reports
	// carrier=up within seconds but the IPv4 lease/route can take 45s–2min to
	// return; dialing the pinned API IPs during that window fails with
	// "network is unreachable" and burns the 6s HTTP retry budget, surfacing a
	// confusing "request certificate: max retries exceeded" to the user. This
	// mirrors the reconnect loop's waitForNetwork guard. It returns the instant
	// the route appears (polled every 500ms), so it is not a static delay —
	// 90s only bounds the slow-wake case, leaving headroom in the 2-min connect
	// context for the handshake itself.
	if !vpn.WaitForDefaultRoute(ctx, 90*time.Second) {
		return fmt.Errorf("network not available: no default route after 90s (is WiFi connected?)")
	}

	cert, err := d.client.RequestCert(ctx, kp, certFeatures)
	if err != nil {
		return fmt.Errorf("request certificate: %w", err)
	}

	cfg := d.cfgSnapshot()
	conn := vpn.NewConnection(d.client, dnsBackend)
	conn.EnableReconnect(cfg.Connection.Reconnect)
	if mode == "proxy" {
		if err := cfg.Proxy.Validate(); err != nil {
			return err
		}
		conn.SetProxyConfig(cfg.Proxy.Socks5Listen, cfg.Proxy.HTTPListen)
	}

	// Wire up event broadcasting
	conn.OnStateChange(func(state vpn.State) {
		d.broadcast(&ipc.Event{
			Type: "state-changed",
			Data: ipc.MarshalData(ipc.StateChangedData{
				State:        state.String(),
				Server:       server.Name,
				Country:      server.ExitCountry,
				EntryCountry: server.EntryCountry,
			}),
		})
	})
	conn.OnLog(func(msg string) {
		// Record every connection message in the daemon log (and so in
		// --log-file), not only in the IPC event stream. Without this the
		// per-step connect messages (protocol selection, routes, DNS, Local
		// Agent) are visible only to an attached TUI and never land in the
		// log, which makes field diagnosis of a bring-up that "connects" but
		// carries no traffic impossible.
		log.Printf("%s", msg)
		d.broadcast(&ipc.Event{
			Type: "log",
			Data: ipc.MarshalData(ipc.LogData{Message: msg}),
		})
	})

	d.broadcast(&ipc.Event{
		Type: "state-changed",
		Data: ipc.MarshalData(ipc.StateChangedData{
			State:        "Connecting",
			Server:       server.Name,
			Country:      server.ExitCountry,
			EntryCountry: server.EntryCountry,
		}),
	})

	// Capture the real IP now — synchronously, while the direct path is still
	// open and before conn.Connect installs the tunnel routes / kill switch that
	// seal it. Running inline (under connectMu) means no capture goroutine can
	// outlive this connect and write into a later one, and a stray dial can't
	// race the route swap and return the VPN IP. Best-effort: on failure "Your
	// IP" just stays empty (tunnel) until a reconnect; proxy mode's live probe
	// refreshes it regardless. Bounded by ipPreConnectTimeout.
	d.captureYourIPPreConnect(mode)

	// killSwitch already reflects the proxy-mode rule (always off) and any
	// profile override — see effectiveFeatures above.
	if err := conn.Connect(ctx, server, kp, cert, certFeatures, killSwitch, protocol, cfg.DNS.CustomDNS, mode); err != nil {
		return err
	}

	// F-11 regression guard: after a successful connect, if the user
	// wanted a kill switch, verify it's actually loaded in the kernel.
	// A disagreement between daemon state and kernel state here means
	// something raced or crashed during setup and the user is not
	// protected — tear the connection down and fail loudly rather than
	// silently leave them unprotected.
	if mode != "proxy" && killSwitch {
		if err := vpn.VerifyKillSwitch(); err != nil {
			log.Printf("Kill switch verification failed after connect: %v — tearing down", err)
			conn.Disconnect()
			return fmt.Errorf("kill switch verification failed post-connect: %w", err)
		}
	}

	d.mu.Lock()
	d.conn = conn
	d.mu.Unlock()

	// Reload config from disk before saving so we don't clobber settings
	// changed by the TUI (e.g., kill switch, protocol) with stale values.
	d.withConfig(func(c *config.Config) {
		c.Reload()
		c.Server.LastServer = server.Name
		c.Server.LastCountry = server.ExitCountry
		c.AddHistory(server.Name)
		c.Save()
	})

	// Start stats broadcast + latency probe tickers
	go d.broadcastStats(conn)
	go d.probeLatencyLoop(conn)
	go d.probeIPsLoop(conn)

	return nil
}

func (d *Daemon) cmdDisconnect() *ipc.Response {
	// Serialize against doConnect. doConnect holds connectMu, nils d.conn early
	// (line ~913) and publishes the new connection only at the very end; a
	// disconnect arriving in that window would otherwise see d.conn == nil and
	// return OK as a no-op, leaving the daemon Connected after an explicit
	// disconnect. Taking connectMu makes the disconnect wait for the in-flight
	// connect to finish, then tear down the connection it published. Safe from
	// deadlock: cmdDisconnect is only dispatched from handleCommand, which holds
	// no locks, and the lock order (connectMu → d.mu) matches doConnect.
	d.connectMu.Lock()
	defer d.connectMu.Unlock()

	d.mu.Lock()
	conn := d.conn
	d.conn = nil
	d.mu.Unlock()

	if conn == nil {
		return &ipc.Response{OK: true}
	}

	if err := conn.Disconnect(); err != nil {
		return &ipc.Response{OK: false, Error: err.Error()}
	}
	return &ipc.Response{OK: true}
}

func (d *Daemon) cmdLogin(params json.RawMessage) *ipc.Response {
	var p ipc.LoginParams
	if err := json.Unmarshal(params, &p); err != nil {
		return &ipc.Response{OK: false, Error: fmt.Sprintf("invalid params: %v", err)}
	}

	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()

	authResp, err := d.client.Login(ctx, p.Username, p.Password)
	if err != nil {
		return &ipc.Response{OK: false, Error: err.Error()}
	}

	if api.Needs2FA(authResp) {
		if p.TwoFA == "" {
			return &ipc.Response{OK: false, Error: "2fa_required"}
		}
		if err := d.client.Submit2FA(ctx, p.TwoFA); err != nil {
			return &ipc.Response{OK: false, Error: err.Error()}
		}
	}

	// Save session
	session := d.client.GetSession()
	d.store.Save(&session)

	// Load VPN info and servers
	d.noteInitResult(d.initSession())

	return &ipc.Response{OK: true}
}

func (d *Daemon) cmdServers() *ipc.Response {
	d.mu.RLock()
	servers := d.serverList
	d.mu.RUnlock()

	filtered := api.FilterServers(servers, api.ServerFilter{OnlineOnly: true}, d.userTier())

	entries := make([]ipc.ServerEntry, 0, len(filtered))
	for _, s := range filtered {
		entries = append(entries, ipc.ServerEntry{
			Name:     s.Name,
			Country:  s.ExitCountry,
			City:     s.City,
			Load:     s.Load,
			Tier:     s.Tier,
			Features: s.Features,
			Online:   true,
		})
	}

	return &ipc.Response{OK: true, Data: ipc.MarshalData(ipc.ServersData{Servers: entries})}
}

func (d *Daemon) cmdLogout() *ipc.Response {
	// Disconnect first if connected
	d.mu.Lock()
	if d.conn != nil {
		d.conn.Disconnect()
		d.conn = nil
	}
	d.client.SetSession("", "", "")
	d.vpnInfo = nil
	d.serverList = nil
	d.mu.Unlock()

	// Delete session file
	d.store.Delete()

	d.broadcast(&ipc.Event{
		Type: "state-changed",
		Data: ipc.MarshalData(ipc.StateChangedData{State: "Disconnected"}),
	})

	return &ipc.Response{OK: true}
}

func (d *Daemon) cmdSettings(params json.RawMessage) *ipc.Response {
	// Reload config from disk to pick up TUI changes, then apply any
	// settings that can take effect on a live connection.
	var oldKS, newKS bool
	d.withConfig(func(c *config.Config) {
		oldKS = c.Connection.KillSwitch
		c.Reload()
		newKS = c.Connection.KillSwitch
	})

	// Apply kill switch change to the live connection immediately
	if oldKS != newKS {
		d.mu.RLock()
		conn := d.conn
		d.mu.RUnlock()
		if conn != nil && conn.State() == vpn.StateConnected && conn.Mode() != "proxy" {
			if err := conn.SetKillSwitch(newKS); err != nil {
				log.Printf("Live kill switch toggle failed: %v", err)
			} else {
				log.Printf("Kill switch %s on live connection", map[bool]string{true: "enabled", false: "disabled"}[newKS])
			}
		}
	}

	snap := d.cfgSnapshot()
	return &ipc.Response{OK: true, Data: ipc.MarshalData(&snap)}
}

func (d *Daemon) userTier() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.vpnInfo != nil {
		return d.vpnInfo.VPN.MaxTier
	}
	return 0
}

// onSystemWake is called by the sleep monitor when the system resumes from suspend.
func (d *Daemon) onSystemWake() {
	d.retryInitSessionIfStuck()

	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()

	if conn == nil {
		return
	}

	// Signal the connection's monitor/reconnect loop to act immediately
	conn.TriggerReconnect()
}

// onNetworkChange is called by the network monitor when a link state
// or address change is observed on the physical network (F-12 fix).
// Behaves identically to onSystemWake — the connection layer is the
// source of truth for whether a reconnect is actually needed, so we
// just poke wakeCh and let monitorConnection decide.
//
// We also refresh the LAN snapshot before the reconnect check. When
// the physical NIC goes down, the kernel purges LAN routes from our
// VPN table, and when it comes back up it only repopulates main —
// meaning even the "handshake is still healthy, no reconnect needed"
// path needs to reinstall its LAN routes to keep local network
// access working without tearing down the tunnel.
func (d *Daemon) onNetworkChange() {
	d.retryInitSessionIfStuck()

	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()

	if conn == nil {
		return
	}
	conn.RefreshLANSnapshot()
	conn.TriggerReconnect()
}

// retryInitSessionIfStuck recovers from a startup where the initial
// initSession failed before the network was usable (e.g. preboot kill
// switch + DHCP not yet completed, DNS not ready). In that state the
// daemon kept the saved session but never loaded a server list, and
// would stay that way until the next process restart — every connect
// attempt failing with "no servers loaded (not authenticated?)".
//
// We re-run initSession when:
//   - the session is still authenticated (so we have something to
//     restore), and
//   - serverList is empty (we never got past the initial fetch), and
//   - no VPN is up (we don't want to interfere with a live tunnel).
//
// initSessionMu.TryLock prevents a flurry of WiFi link events from
// stacking up multiple in-flight retries; if one is already running,
// the next event becomes a no-op and the in-flight call will see the
// fresh network state itself.
//
// On a successful recovery we also kick autoConnect once: the original
// goroutine has already returned (sessionReady fired with no servers),
// so without this the user would have to connect manually even with
// AutoConnect enabled.
func (d *Daemon) retryInitSessionIfStuck() {
	d.mu.RLock()
	needsRetry := d.client.IsAuthenticated() &&
		len(d.serverList) == 0 &&
		d.conn == nil
	nextAttempt := d.initNextAttempt
	d.mu.RUnlock()
	if !needsRetry {
		return
	}

	// Pacing gate. Netlink events are not a signal that anything has
	// changed at Proton's end — on a laptop they fire continuously from
	// WiFi roaming, powersave carrier flaps, DHCP renewals, IPv6
	// privacy-address rotation and container veth churn. Retrying a
	// failed init on every one of them is what turned a single 429 into
	// a permanent one.
	if !nextAttempt.IsZero() && time.Now().Before(nextAttempt) {
		return
	}

	// If the API client is already parked in a rate-limit cooldown there
	// is nothing to gain by starting an attempt that cannot send.
	if remaining := d.client.RateLimitedFor(); remaining > 0 {
		return
	}

	if !d.initSessionMu.TryLock() {
		return
	}
	go func() {
		defer d.initSessionMu.Unlock()

		// Re-check under the lock: the attempt we queued behind may have
		// already succeeded, making this one redundant.
		d.mu.RLock()
		stillStuck := len(d.serverList) == 0 && d.conn == nil
		d.mu.RUnlock()
		if !stillStuck {
			return
		}

		log.Printf("Bootstrap recovery: re-running initSession (no servers loaded)")
		d.noteInitResult(d.initSession())

		d.mu.RLock()
		recovered := len(d.serverList) > 0 && d.conn == nil
		d.mu.RUnlock()
		if recovered && d.cfgSnapshot().Connection.AutoConnect {
			go d.doAutoConnect()
		}
	}()
}

func (d *Daemon) broadcast(evt *ipc.Event) {
	d.clientsMu.RLock()
	defer d.clientsMu.RUnlock()
	for c := range d.clients {
		c.SendEvent(evt) // ignore errors, client may have disconnected
	}
}

func (d *Daemon) broadcastStats(conn *vpn.Connection) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			d.mu.RLock()
			cur := d.conn
			d.mu.RUnlock()

			if cur == nil || cur != conn {
				return // disconnected or superseded by a newer connection
			}

			// During reconnection, keep the goroutine alive but skip stats.
			// This prevents the goroutine from exiting permanently when the
			// connection temporarily enters Reconnecting/Connecting state.
			if conn.State() != vpn.StateConnected {
				continue
			}

			stats, err := conn.Stats()
			if err != nil {
				continue
			}

			// Feed the rate tracker and read back the averaged rates plus
			// the latest latency probe, all under one lock.
			d.mu.Lock()
			d.rates.Add(stats.RxBytes, stats.TxBytes, time.Now())
			rx, tx := d.rates.Rates()
			lat := d.latencyMS
			d.mu.Unlock()

			d.broadcast(&ipc.Event{
				Type: "stats-update",
				Data: ipc.MarshalData(ipc.StatsUpdateData{
					RxBytes:   stats.RxBytes,
					TxBytes:   stats.TxBytes,
					Handshake: stats.LastHandshake.Unix(),
					RxRate:    rx,
					TxRate:    tx,
					LatencyMS: lat,
				}),
			})
		}
	}
}

// proxyProbeHost is the hostname resolved by the latency probe. It mirrors the
// value used by the proxy-mode readiness check in internal/vpn (unexported
// there); resolving a well-known Proton host exercises the tunnel DNS.
const proxyProbeHost = "proton.me"

const (
	latencyProbeInterval = 10 * time.Second // §10
	latencyProbeTimeout  = 3 * time.Second
)

const (
	ipProbeInterval       = 60 * time.Second // self-heal re-probe cadence once settled
	ipProbeTimeout        = 5 * time.Second  // per location call
	ipPreConnectTimeout   = 3 * time.Second  // best-effort real-IP capture before kill switch
	ipProbeStateTick      = 3 * time.Second  // loop wake cadence: state checks + quick retries
	ipInitialProbeBackoff = 3 * time.Second  // min gap between quick retries in the initial window
	ipInitialProbeTries   = 3                // quick attempts before dropping "checking…" to "—"
)

// locateIP returns the IP Proton observes over the daemon's default (host) path.
func (d *Daemon) locateIP(ctx context.Context) (string, error) {
	if d.locate != nil {
		return d.locate(ctx)
	}
	loc, err := d.client.GetLocationProbe(ctx)
	if err != nil {
		return "", err
	}
	return loc.IP, nil
}

// locateIPVia returns the IP Proton observes for a location request dialed
// through conn's tunnel netstack (proxy-mode VPN-IP probe).
func (d *Daemon) locateIPVia(ctx context.Context, conn *vpn.Connection) (string, error) {
	if d.locateVia != nil {
		return d.locateVia(ctx, conn)
	}
	n := conn.LatencyNet()
	if n == nil {
		return "", fmt.Errorf("no netstack handle for VPN-IP probe")
	}
	loc, err := d.client.GetLocationVia(ctx, n.DialContext)
	if err != nil {
		return "", err
	}
	return loc.IP, nil
}

// probeLatencyLoop measures the DNS-probe RTT every latencyProbeInterval and
// stores it in d.latencyMS. In proxy mode the probe runs over the netstack
// handle; in tunnel mode it uses the host resolver (which points at the tunnel
// DNS while connected). It mirrors broadcastStats's guards: it stops when the
// daemon context is done or the connection is gone/superseded, and skips (keeps
// running) while not connected (e.g. during a reconnect).
func (d *Daemon) probeLatencyLoop(conn *vpn.Connection) {
	ticker := time.NewTicker(latencyProbeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			d.mu.RLock()
			cur := d.conn
			d.mu.RUnlock()
			if cur == nil || cur != conn {
				return // disconnected or superseded by a newer connection
			}
			if conn.State() != vpn.StateConnected {
				continue
			}

			// Build the probe each tick so proxy mode picks up the current
			// netstack handle (it changes across reconnects).
			probe := latencyProbe(conn)
			if probe == nil {
				continue // proxy tunnel not ready yet
			}

			ctx, cancel := context.WithTimeout(d.ctx, latencyProbeTimeout)
			ms, err := measureLatency(ctx, time.Now, probe)
			cancel()
			if err != nil {
				continue // a failed probe leaves the last good value in place
			}

			d.mu.Lock()
			if d.conn == conn {
				d.latencyMS = ms
			}
			d.mu.Unlock()
		}
	}
}

// connState reads conn's state, honoring the stateOf test seam.
func (d *Daemon) connState(conn *vpn.Connection) vpn.State {
	if d.stateOf != nil {
		return d.stateOf(conn)
	}
	return conn.State()
}

// refreshAPIConns drops pooled idle API connections so the next location probe
// dials fresh. Honors the refreshConns test seam; otherwise calls the client
// (and is a no-op when the client is nil, as in probe unit tests). See
// Client.CloseIdleConnections for why this matters in tunnel mode.
func (d *Daemon) refreshAPIConns() {
	if d.refreshConns != nil {
		d.refreshConns()
		return
	}
	if d.client != nil {
		d.client.CloseIdleConnections()
	}
}

// acceptTunnelVPNIP reports whether a tunnel-mode direct-probe result may be
// stored as the VPN IP. During a reconnect the tunnel routes drop while the kill
// switch still passes API IPs out the physical NIC, so a direct probe in flight
// can egress and return the *real* IP. Reject a value equal to the captured real
// IP so the "VPN IP" row can never show the user's real public IP.
func acceptTunnelVPNIP(probed, realIP string) bool {
	return probed != "" && probed != realIP
}

// dueForProbe decides whether the IP-probe loop should run a network probe this
// tick. Before the first value lands it retries quickly (bounded) so the UI does
// not sit at "checking…"/"—" for the full interval; once that quick window is
// spent — or once a value has settled — it re-probes on the self-heal cadence, so
// an initial run of failures still recovers when the endpoint/cooldown clears.
// Pure, so the policy is unit-testable without timers.
func dueForProbe(settled bool, quickTries int, since time.Duration) bool {
	if !settled && quickTries < ipInitialProbeTries {
		return since >= ipInitialProbeBackoff
	}
	return since >= ipProbeInterval
}

// probeIPsLoop keeps the live Your-IP / VPN-IP readings current for conn. It
// probes immediately after connect, retries quickly until the first reading
// lands (keeping the "checking…" state honest), then self-heals every
// ipProbeInterval. On an in-place auto-reconnect (same conn, so d.conn is
// unchanged) it re-arms "checking…" and re-probes promptly rather than showing a
// stale value for up to a full interval. Mirrors probeLatencyLoop's guards.
func (d *Daemon) probeIPsLoop(conn *vpn.Connection) {
	ticker := time.NewTicker(ipProbeStateTick)
	defer ticker.Stop()

	var (
		settled    bool      // stored at least one value since the last (re)connect
		prevConn   bool      // conn was Connected at the previous tick
		quickTries int       // quick retries used in the current initial window
		lastProbe  time.Time // when the last network probe ran
		probeNow   = true    // immediate first probe on entry
	)

	for {
		d.mu.RLock()
		cur := d.conn
		d.mu.RUnlock()
		if cur == nil || cur != conn {
			return // disconnected or superseded
		}
		connected := d.connState(conn) == vpn.StateConnected

		// Start of a connected episode (initial connect or reconnect): drop any
		// pooled idle API connection before the first probe. The pre-connect
		// capture opens a keep-alive connection to the API over the physical NIC;
		// reused after the tunnel is up it no longer has a valid path, so the
		// tunnel-mode probe stalls or returns the real IP (rejected) and the
		// VPN-IP row sticks at "—". A fresh dial egresses through the tunnel.
		if connected && !prevConn {
			d.refreshAPIConns()
		}

		// In-place auto-reconnect: re-arm "checking…" and re-probe promptly.
		if connected && !prevConn && settled {
			d.storeIP(conn, func() { d.ipProbing = true })
			settled, quickTries, probeNow = false, 0, true
		}
		prevConn = connected

		if connected && !probeNow {
			probeNow = dueForProbe(settled, quickTries, time.Since(lastProbe))
		}
		if connected && probeNow {
			probeNow = false
			got := d.probeIPsOnce(conn, conn.Mode())
			lastProbe = time.Now()
			switch {
			case got:
				settled = true
				d.storeIP(conn, func() { d.ipProbing = false })
			case !settled:
				quickTries++
				if quickTries >= ipInitialProbeTries {
					// Initial window exhausted without a reading: drop
					// "checking…" to "—"; self-heal continues at the interval.
					d.storeIP(conn, func() { d.ipProbing = false })
				}
			}
		}

		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// probeIPsOnce performs the mode-appropriate location reads and stores them,
// returning whether at least one value was stored this call. mode is passed in
// (not read from conn) so it is unit-testable without a real Connect(). Proxy:
// yourIP via the direct path (clears the pre-connect marker), vpnIP via the
// netstack (which fails closed when the tunnel is down). Tunnel: vpnIP via the
// direct (tunneled) path, gated on the connection still being up and guarded so
// a probe that leaked the real IP during a reconnect is rejected. Each read has
// its own timeout; a failed read leaves the prior value in place.
func (d *Daemon) probeIPsOnce(conn *vpn.Connection, mode string) bool {
	got := false
	if mode == "proxy" {
		if ip, ok := d.runLocate(func(ctx context.Context) (string, error) { return d.locateIP(ctx) }); ok {
			d.storeIP(conn, func() { d.yourIP = ip; d.yourIPPreConnect = false; got = true })
		}
		if ip, ok := d.runLocate(func(ctx context.Context) (string, error) { return d.locateIPVia(ctx, conn) }); ok {
			d.storeIP(conn, func() { d.vpnIP = ip; got = true })
		}
	} else {
		if ip, ok := d.runLocate(func(ctx context.Context) (string, error) { return d.locateIP(ctx) }); ok && d.connState(conn) == vpn.StateConnected {
			d.storeIP(conn, func() {
				if acceptTunnelVPNIP(ip, d.yourIP) {
					d.vpnIP = ip
					got = true
				}
			})
		}
	}
	return got
}

// runLocate runs one location read under its own timeout. Returns ("", false) on
// error or empty.
func (d *Daemon) runLocate(fn func(ctx context.Context) (string, error)) (string, bool) {
	ctx, cancel := context.WithTimeout(d.ctx, ipProbeTimeout)
	defer cancel()
	ip, err := fn(ctx)
	if err != nil || ip == "" {
		return "", false
	}
	return ip, true
}

// storeIP applies set under d.mu only while conn is still the live connection,
// so a probe that finishes after a reconnect cannot write stale state.
func (d *Daemon) storeIP(conn *vpn.Connection, set func()) {
	d.mu.Lock()
	if d.conn == conn {
		set()
	}
	d.mu.Unlock()
}

// latencyProbe returns the DNS probe for conn, or nil when the proxy tunnel has
// no netstack handle yet (so the caller skips this tick).
func latencyProbe(conn *vpn.Connection) func(context.Context) error {
	if conn.Mode() == "proxy" {
		n := conn.LatencyNet()
		if n == nil {
			return nil
		}
		return func(ctx context.Context) error {
			_, err := n.LookupContextHost(ctx, proxyProbeHost)
			return err
		}
	}
	return func(ctx context.Context) error {
		_, err := net.DefaultResolver.LookupHost(ctx, proxyProbeHost)
		return err
	}
}
