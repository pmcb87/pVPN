package vpn

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/tun/netstack"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/network"
	"github.com/YourDoritos/pvpn/internal/proxy"
	"github.com/YourDoritos/pvpn/internal/stealth"
)

// State represents the VPN connection state.
type State int

const (
	StateDisconnected State = iota
	StateConnecting
	StateConnected
	StateDisconnecting
	StateReconnecting
	StateError
)

func (s State) String() string {
	switch s {
	case StateDisconnected:
		return "Disconnected"
	case StateConnecting:
		return "Connecting"
	case StateConnected:
		return "Connected"
	case StateDisconnecting:
		return "Disconnecting"
	case StateReconnecting:
		return "Reconnecting"
	case StateError:
		return "Error"
	default:
		return "Unknown"
	}
}

// ConnectionInfo holds details about the active connection.
type ConnectionInfo struct {
	ServerName       string
	ServerIP         string
	ServerCountry    string
	EntryCountry     string // Non-empty for Secure Core connections
	ExitIP           string // Connected server's listed exit IP; may differ from the observed public IP for Secure Core
	ConnectedAt      time.Time
	State            State
	ForwardedPort    uint16
	ForwardedProto   string // "TCP+UDP", "UDP", or "" when unmapped
	PortForwardLocal string // proxy relay health: "relaying", "no-local-listener", or "" (tunnel/none)
	LastError        error
}

// Connection manages the full VPN connection lifecycle.
type Connection struct {
	mu sync.RWMutex

	client     *api.Client
	dnsBackend network.DNSBackend

	wg         Tunnel
	stealthMgr Tunnel
	// proxyTun is the netstack tunnel used by proxy mode. It is non-nil
	// only while connected in proxy mode, and is also stored in wg or
	// stealthMgr so Stats() and teardown() work unchanged.
	proxyTun *netstackTunnel
	// proxy is the local SOCKS5/HTTP listener server for proxy mode. It is
	// owned by the logical proxy session, not a single connect attempt:
	// created once by doConnectProxy, kept bound across reconnects, and
	// closed only on full teardown (user disconnect or connect failure).
	proxy           *proxy.Server
	proxySOCKS5Addr string
	proxyHTTPAddr   string
	routes          Router
	ks              KillSwitch
	la              *LocalAgent
	portFwd         *PortForwarder
	portRelay       *proxy.Relay
	sysctl          *sysctlHardener // F-10: ARP/LAN leak defenses
	info            ConnectionInfo
	protocol        string // "wireguard" or "stealth"
	mode            string // "", "tunnel" (host tunnel) or "proxy" (netstack + local proxy)
	onState         func(State)
	onLog           func(string)

	// Reconnection state
	reconnect       bool
	reconnectCancel context.CancelFunc
	lastServer      *api.LogicalServer
	lastCertFeats   api.CertificateFeatures
	lastKillSwitch  bool
	lastProtocol    string
	lastCustomDNS   []string

	// lastKeyPair / lastCert are the credentials the live tunnel was
	// built with. Proton certificates are valid for 7 days and are not
	// bound to a particular server, so a reconnect can reuse them.
	// Minting a fresh one per attempt — which is what this did before —
	// made every wake and every link flap cost a /vpn/v1/certificate
	// call, the most aggressively rate-limited endpoint we touch.
	lastKeyPair *api.KeyPair
	lastCert    *api.CertificateResponse

	// Wake channel — poked by daemon on system resume to skip backoff
	wakeCh chan struct{}
}

// tunnelIfIndex returns the interface index for whichever tunnel is active.
func (c *Connection) tunnelIfIndex() int {
	if c.stealthMgr != nil {
		return c.stealthMgr.IfIndex()
	}
	if c.wg != nil {
		return c.wg.IfIndex()
	}
	return 0
}

// activeTunnelName returns the live host-tunnel interface name (utunN on macOS,
// pvpn0 on Linux), or "" when there is no host tunnel or the active tunnel is a
// netstack (proxy) tunnel with no OS interface. Mirrors tunnelIfIndex's
// selection. Caller holds c.mu.
func (c *Connection) activeTunnelName() string {
	if c.stealthMgr != nil {
		return c.stealthMgr.InterfaceName()
	}
	if c.wg != nil {
		return c.wg.InterfaceName()
	}
	return ""
}

// NewConnection creates a new VPN connection manager.
func NewConnection(client *api.Client, dnsBackend network.DNSBackend) *Connection {
	return &Connection{
		client:     client,
		dnsBackend: dnsBackend,
		info:       ConnectionInfo{State: StateDisconnected},
		wakeCh:     make(chan struct{}, 1),
	}
}

// OnStateChange registers a callback for state changes.
func (c *Connection) OnStateChange(fn func(State)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onState = fn
}

// OnLog registers a callback for log messages (from Local Agent etc.).
func (c *Connection) OnLog(fn func(string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onLog = fn
}

// Info returns the current connection info.
func (c *Connection) Info() ConnectionInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	info := c.info
	// The port mapping is acquired in the background and can lapse, so
	// read it live rather than trusting what was set at connect time.
	if c.portFwd != nil {
		info.ForwardedPort = c.portFwd.Port()
		info.ForwardedProto = c.portFwd.Protocols()
	}
	if c.portRelay != nil {
		info.PortForwardLocal = c.portRelay.LocalStatus()
	}
	return info
}

// State returns the current connection state.
func (c *Connection) State() State {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.info.State
}

// Protocol returns the active protocol ("wireguard" or "stealth").
func (c *Connection) Protocol() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.protocol
}

// Mode returns the connection mode: "" or "tunnel" for the host tunnel,
// "proxy" for the netstack + local proxy path.
func (c *Connection) Mode() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.mode
}

// currentNet returns the netstack handle for the live proxy tunnel, or nil
// when there is no proxy tunnel (tunnel mode, or not connected).
func (c *Connection) currentNet() *netstack.Net {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.proxyTun != nil {
		return c.proxyTun.Net()
	}
	return nil
}

// SetProxyConfig stores the loopback listen addresses for proxy mode. The
// daemon calls this before Connect in proxy mode; doConnectProxy reads them
// to bind the local SOCKS5/HTTP server.
func (c *Connection) SetProxyConfig(socks5, http string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.proxySOCKS5Addr = socks5
	c.proxyHTTPAddr = http
}

// ProxyAddrs returns the actually-bound SOCKS5 and HTTP listener addresses,
// or "","" when no proxy server is running (tunnel mode, or not connected).
func (c *Connection) ProxyAddrs() (socks5, http string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.proxy != nil {
		return c.proxy.Addrs()
	}
	return "", ""
}

// ProxyActiveConns reports the number of proxied connections currently in
// flight. It is 0 in tunnel mode (no proxy server), when not connected, or
// when the proxy is idle.
func (c *Connection) ProxyActiveConns() int {
	c.mu.RLock()
	p := c.proxy
	c.mu.RUnlock()
	if p == nil {
		return 0
	}
	return p.ActiveConns()
}

// LatencyNet returns the netstack handle used for a proxy-mode DNS latency
// probe, or nil in tunnel mode (where the probe uses the host resolver, which
// points at the tunnel DNS while connected).
func (c *Connection) LatencyNet() *netstack.Net { return c.currentNet() }

// proxyDialerProvider is the proxy.DialerProvider handed to the local proxy
// server. It returns a live Dialer over the current netstack when a tunnel is
// up, or the nil interface during the teardown→reconnect window so in-flight
// proxy requests fail cleanly (SOCKS5 0x01 / HTTP 502) and resume once the new
// tunnel is up. The method value c.proxyDialerProvider is a proxy.DialerProvider.
func (c *Connection) proxyDialerProvider() proxy.Dialer {
	c.mu.RLock()
	tun := c.proxyTun
	c.mu.RUnlock()
	if tun == nil {
		return nil
	}
	n := tun.Net()
	if n == nil {
		return nil
	}
	return nsDialer{n: n, localV4: tun.LocalV4()}
}

// Connect establishes a VPN connection to the given server.
// On ANY failure, all partially-created resources are torn down so the
// host network is never left in a broken state.
//
// Protocol can be "wireguard", "stealth", or "smart".
// Smart mode tries WireGuard first, then falls back to stealth on failure.
func (c *Connection) Connect(ctx context.Context, server *api.LogicalServer, kp *api.KeyPair, cert *api.CertificateResponse, certFeatures api.CertificateFeatures, enableKillSwitch bool, protocol string, customDNS []string, mode string) error {
	c.setState(StateConnecting)

	// Store connection params for reconnection
	c.mu.Lock()
	c.lastServer = server
	c.lastCertFeats = certFeatures
	c.lastKillSwitch = enableKillSwitch
	c.lastProtocol = protocol
	c.lastCustomDNS = customDNS
	c.mode = mode
	c.mu.Unlock()

	var err error
	if protocol == "" || protocol == "smart" {
		err = c.connectSmart(ctx, server, kp, cert, certFeatures, enableKillSwitch, customDNS)
	} else {
		err = c.connectWithProtocol(ctx, server, kp, cert, certFeatures, enableKillSwitch, protocol, customDNS)
	}

	if err == nil {
		// Start monitoring for reconnection
		c.monitorConnection()
	} else {
		// Overall connect failure — full teardown of the logical session,
		// including the local proxy server. No-op in tunnel mode (c.proxy
		// is nil). On success the server is kept so it survives reconnects.
		c.closeProxyServer()
	}
	return err
}

// connectSmart tries WireGuard first (5s timeout), falls back to stealth.
func (c *Connection) connectSmart(ctx context.Context, server *api.LogicalServer, kp *api.KeyPair, cert *api.CertificateResponse, certFeatures api.CertificateFeatures, enableKillSwitch bool, customDNS []string) error {
	if c.onLog != nil {
		c.onLog("Smart: trying WireGuard...")
	}

	// Try WireGuard with a short 5s probe timeout
	err := c.connectWithProtocol(ctx, server, kp, cert, certFeatures, enableKillSwitch, "wireguard", customDNS, 5*time.Second)
	if err == nil {
		if c.onLog != nil {
			c.onLog("Smart: WireGuard connected")
		}
		return nil
	}

	if c.onLog != nil {
		c.onLog("Smart: WireGuard blocked, switching to Stealth...")
	}

	// WireGuard failed — need fresh keys for the new connection
	kp2, err2 := api.GenerateKeyPair()
	if err2 != nil {
		return fmt.Errorf("smart fallback keygen: %w (original: %w)", err2, err)
	}
	cert2, err2 := c.client.RequestCert(ctx, kp2, certFeatures)
	if err2 != nil {
		return fmt.Errorf("smart fallback cert: %w (original: %w)", err2, err)
	}

	c.setState(StateConnecting)
	return c.connectWithProtocol(ctx, server, kp2, cert2, certFeatures, enableKillSwitch, "stealth", customDNS, 15*time.Second)
}

func (c *Connection) connectWithProtocol(ctx context.Context, server *api.LogicalServer, kp *api.KeyPair, cert *api.CertificateResponse, certFeatures api.CertificateFeatures, enableKillSwitch bool, protocol string, customDNS []string, laTimeout ...time.Duration) error {
	c.mu.Lock()
	c.protocol = protocol
	// If a kill switch already exists (reconnection), preserve it on failure
	existingKS := c.ks != nil
	c.mu.Unlock()

	err := c.doConnect(ctx, server, kp, cert, certFeatures, enableKillSwitch, protocol, customDNS, laTimeout...)
	if err != nil {
		c.teardown(existingKS)
		c.setState(StateDisconnected)
		return err
	}
	return nil
}

// doConnect does the actual connection work. Caller handles cleanup on error.
func (c *Connection) doConnect(ctx context.Context, server *api.LogicalServer, kp *api.KeyPair, cert *api.CertificateResponse, certFeatures api.CertificateFeatures, enableKillSwitch bool, protocol string, customDNS []string, laTimeouts ...time.Duration) error {
	c.mu.RLock()
	mode := c.mode
	c.mu.RUnlock()
	if mode == "proxy" {
		return c.doConnectProxy(ctx, server, kp, cert, protocol, customDNS, laTimeouts...)
	}

	// Find best physical server
	ps := server.BestServer()
	if ps == nil {
		return fmt.Errorf("no online physical server for %s", server.Name)
	}

	serverIP := net.ParseIP(ps.EntryIP)
	if serverIP == nil {
		return fmt.Errorf("invalid server IP: %s", ps.EntryIP)
	}

	// Step 0: Swap the preboot kill switch table for a runtime one that
	// allows the NEW server IP, BEFORE bringing the tunnel up.
	//
	// Without this step, the preboot unit's table (loaded at early boot)
	// is still in force here — and it only allows the previous
	// connect's serverIP. Any handshake to a fresh server (different
	// IP) would be dropped by the policy-drop chain and time out. We
	// hit exactly this on Arch VM during F-3 verification: the
	// preboot table had server 79.127.141.56 baked in, but "fastest"
	// picked a stealth relay at 194.126.177.15, and the TCP dial for
	// the handshake timed out because the kill switch blocked it.
	//
	// If the user has the kill switch enabled, we replace the table
	// with one targeted at the new server (Enable is idempotent and
	// atomically swaps). If the user disabled the kill switch but a
	// preboot table is still sitting around (edge case: killswitch
	// toggled off without a reconnect, or daemon crashed mid-flow),
	// we tear it down here so the handshake can go through.
	if enableKillSwitch {
		ks, err := newKillSwitch()
		if err != nil {
			return fmt.Errorf("create kill switch: %w", err)
		}
		// Prefer the pinned API IPs that pvpnd loaded at startup from
		// /var/lib/pvpn/api-ips.txt — at this point in the flow DNS is
		// still blocked by the preboot kill switch, so a ResolveAPIHosts
		// call would try net.LookupHost and fail. The pinned list is the
		// same one used by the HTTP client, so it is the freshest set we
		// can get without going through the tunnel.
		var apiIPs []net.IP
		for _, s := range c.client.PinnedAPIIPs() {
			if ip := net.ParseIP(s); ip != nil {
				apiIPs = append(apiIPs, ip)
			}
		}
		if len(apiIPs) == 0 {
			// No pinned IPs (fresh install, never connected) — fall back
			// to DNS. This works on the cold-install path because no
			// preboot table exists yet, so DNS is unrestricted.
			resolved, err := ResolveAPIHosts(c.client.BaseURL())
			if err != nil {
				log.Printf("kill switch: failed to pre-resolve API hosts: %v", err)
			}
			apiIPs = resolved
		}
		if err := ks.Enable(serverIP, apiIPs); err != nil {
			return fmt.Errorf("enable kill switch: %w", err)
		}
		c.mu.Lock()
		c.ks = ks
		c.mu.Unlock()
	} else {
		clearLeftoverKillSwitch()
	}

	// Step 0.5: Apply sysctl hardening (F-10). This closes the ARP/LAN
	// leak class where the tunnel IP can be discovered via ARP on the
	// physical NIC. Apply is idempotent — on a reconnect the existing
	// hardener is reused and the already-changed values are not
	// re-saved (so Revert still restores the ORIGINAL pre-pVPN values).
	c.mu.Lock()
	if c.sysctl == nil {
		c.sysctl = newSysctlHardener()
		c.sysctl.Apply()
	}
	c.mu.Unlock()

	// Step 1: Create tunnel (kernel WireGuard or stealth WireGuard-over-TLS)
	var tunnelName string
	var tunnelIfIndex int

	if protocol == "stealth" {
		// Fetch client config for the correct stealth TCP port
		stealthPort := stealth.DefaultStealthPort
		clientCfg, err := c.client.GetClientConfig(ctx)
		if err == nil && len(clientCfg.DefaultPorts.WireGuard.TCP) > 0 {
			stealthPort = clientCfg.DefaultPorts.WireGuard.TCP[0]
		}

		tun, err := newTunnel("stealth", c.onLog)
		if err != nil {
			return err
		}
		tcfg := &TunnelConfig{
			PrivateKey: kp.WireGuardPrivateKey,
			PublicKey:  ps.X25519PublicKey,
			ServerIP:   ps.EntryIP,
			Port:       stealthPort,
			Address:    DefaultVPNAddress,
			Protocol:   "stealth",
		}
		if err := tun.Up(tcfg); err != nil {
			return fmt.Errorf("bring up stealth tunnel: %w", err)
		}
		c.mu.Lock()
		c.stealthMgr = tun
		c.mu.Unlock()
		tunnelName = tun.InterfaceName()
		tunnelIfIndex = tun.IfIndex()
	} else {
		tun, err := newTunnel("wireguard", c.onLog)
		if err != nil {
			return err
		}
		tcfg := &TunnelConfig{
			PrivateKey: kp.WireGuardPrivateKey,
			PublicKey:  ps.X25519PublicKey,
			Endpoint:   fmt.Sprintf("%s:51820", ps.EntryIP),
			Address:    DefaultVPNAddress,
			Protocol:   "wireguard",
		}
		if err := tun.Up(tcfg); err != nil {
			tun.Close()
			return fmt.Errorf("bring up wireguard: %w", err)
		}
		c.mu.Lock()
		c.wg = tun
		c.mu.Unlock()
		tunnelName = tun.InterfaceName()
		tunnelIfIndex = tun.IfIndex()
	}

	// Step 1.5: Now that the utun exists, widen the kill switch to permit
	// egress ON the tunnel interface. The step-0 Enable ran before the utun
	// existed, so its pf ruleset has no `pass out on <utun>`; without this,
	// `block drop out quick all` would drop every in-tunnel packet (DNS to
	// 10.2.0.1 included) before wireguard-go can encrypt it, and the handshake
	// / Local Agent below would time out. Implemented only by the macOS kill
	// switch (darwinKillSwitch.SetTunnelInterface); on Linux the nftables
	// ruleset already allows the fixed interface name, so the type assertion is
	// false and this is a no-op.
	if enableKillSwitch {
		c.mu.RLock()
		ks := c.ks
		c.mu.RUnlock()
		if setter, ok := ks.(interface{ SetTunnelInterface(string) error }); ok {
			if err := setter.SetTunnelInterface(tunnelName); err != nil {
				return fmt.Errorf("kill switch: allow tunnel interface %s: %w", tunnelName, err)
			}
		}
	}

	// Step 2: Set up fwmark-based policy routing
	routes := newRouter(c.onLog)
	if err := routes.Up(tunnelName, serverIP); err != nil {
		return fmt.Errorf("setup routes: %w", err)
	}
	c.mu.Lock()
	c.routes = routes
	c.mu.Unlock()

	// Step 3: Start Local Agent (mTLS connection to VPN server)
	features := DefaultFeatures(&certFeatures, server)
	la, err := NewLocalAgent(kp, cert, ps.Domain, features)
	if err != nil {
		return fmt.Errorf("create local agent: %w", err)
	}
	la.onLog = c.onLog
	c.mu.Lock()
	c.la = la
	c.mu.Unlock()

	laTimeout := 15 * time.Second
	if len(laTimeouts) > 0 && laTimeouts[0] > 0 {
		laTimeout = laTimeouts[0]
	}
	if err := la.WaitConnected(laTimeout); err != nil {
		return fmt.Errorf("local agent: %w", err)
	}

	// Step 4: Configure DNS
	var dnsServers []net.IP
	if len(customDNS) > 0 {
		for _, addr := range customDNS {
			if ip := net.ParseIP(addr); ip != nil {
				dnsServers = append(dnsServers, ip)
			}
		}
	}
	if len(dnsServers) == 0 {
		dnsServers = []net.IP{net.ParseIP("10.2.0.1")}
	}
	if err := c.dnsBackend.SetDNS(tunnelIfIndex, dnsServers); err != nil {
		// Deliberately fatal. The kill switch permits LAN egress so that
		// local network access keeps working (see buildRules), which means
		// a system resolver on the LAN would still be reachable if we
		// carried on here, and queries would reach the ISP in plaintext.
		// Failing the connect is the safe outcome; the error needs to say
		// enough for the user to act on it.
		return fmt.Errorf("setup DNS (%s): %w\n"+
			"pVPN will not connect without control of DNS, because queries "+
			"would otherwise reach your ISP unprotected. Enabling "+
			"systemd-resolved is usually the most reliable fix",
			c.dnsBackend.Name(), err)
	}

	// Step 5: Kill switch was already enabled at Step 0 (before tunnel
	// up) if requested. Refresh the API IP set now that the tunnel is
	// up — in-tunnel DNS can resolve vpn-api.proton.me to the current
	// set of addresses, which we then use to update the reconnect set
	// and rewrite /var/lib/pvpn/api-ips.txt for the next reboot. This
	// keeps the pinned list from going stale if Proton rotates API IPs.
	if enableKillSwitch && c.ks != nil {
		if ips, err := ResolveAPIHosts(c.client.BaseURL()); err == nil && len(ips) > 0 {
			if err := c.ks.RefreshAPIIPs(ips); err != nil {
				log.Printf("kill switch: refresh api IPs: %v", err)
			}
			if err := WritePrebootKillSwitch(serverIP, ips); err != nil {
				log.Printf("kill switch: rewrite preboot state: %v", err)
			}
			// Update the HTTP client's pinned set too so future API
			// calls use the freshest IPs.
			pinned := make([]string, 0, len(ips))
			for _, ip := range ips {
				if v4 := ip.To4(); v4 != nil {
					pinned = append(pinned, v4.String())
				}
			}
			c.client.SetPinnedAPIIPs(pinned)
		}
	}

	// Step 6: Start port forwarding if enabled (must be after full tunnel config)
	if certFeatures.PortForwarding {
		// Proton's documentation states two preconditions here: that port
		// forwarding requires a P2P server, and that it cannot be combined
		// with moderate (Type 2) NAT. Both were measured against live
		// servers and neither held.
		//
		//   DE#655, no P2P flag, port forwarding on:  port granted,
		//     UDP and TCP both reachable from outside the tunnel.
		//   DE#772, P2P, moderate NAT on:             port granted,
		//     UDP and TCP both reachable.
		//
		// So no warning is emitted for either. Warning about conditions we
		// have not reproduced would teach users to ignore the ones that
		// are real, and the documentation has already been wrong once
		// here (see natPMPInternalPort).
		// The forwarder lives as long as the connection, not as long as
		// the connect call; teardown ends it via Stop().
		c.mu.RLock()
		onLog := c.onLog
		c.mu.RUnlock()
		pf := NewPortForwarder(onLog)
		c.mu.Lock()
		c.portFwd = pf
		c.mu.Unlock()
	}

	// Success
	var entryCountry string
	if server.IsSecureCore() {
		entryCountry = server.EntryCountry
	}
	c.mu.Lock()
	// Remember the credentials this tunnel was built with so a reconnect
	// can reuse them instead of minting a new certificate.
	c.lastKeyPair = kp
	c.lastCert = cert
	c.info = ConnectionInfo{
		ServerName:    server.Name,
		ServerIP:      ps.EntryIP,
		ServerCountry: server.ExitCountry,
		EntryCountry:  entryCountry,
		ExitIP:        ps.ExitIP,
		ConnectedAt:   time.Now(),
		State:         StateConnected,
	}
	c.mu.Unlock()

	if c.onState != nil {
		c.onState(StateConnected)
	}

	return nil
}

// doConnectProxy brings up the userspace netstack tunnel used by proxy
// mode. Unlike tunnel mode it installs no kill switch, sysctl hardening,
// routes, DNS backend, local agent, or port forwarding: all traffic is
// carried in-process and dialed through the netstack, so there is nothing
// on the host to protect or clean up. "Connected" is determined by a
// WireGuard handshake plus a DNS probe through the tunnel rather than by
// the Local Agent. Caller handles cleanup on error.
func (c *Connection) doConnectProxy(ctx context.Context, server *api.LogicalServer, kp *api.KeyPair, cert *api.CertificateResponse, protocol string, customDNS []string, laTimeouts ...time.Duration) error {
	ps := server.BestServer()
	if ps == nil {
		return fmt.Errorf("no online physical server for %s", server.Name)
	}
	if ps.EntryIP == "" {
		return fmt.Errorf("physical server %s has no entry IP", ps.Domain)
	}

	// Create the local proxy listener server once per logical proxy session.
	// Bound early (before any tunnel is built) so a bad or in-use listen
	// address fails the connect fast. Smart fallback's second attempt and
	// every reconnect re-enter doConnectProxy and REUSE this server — the
	// dialer provider returns nil while the tunnel is down, so the listeners
	// stay bound and requests fail cleanly until the new tunnel is up.
	c.mu.RLock()
	haveProxy := c.proxy != nil
	socks5Addr := c.proxySOCKS5Addr
	httpAddr := c.proxyHTTPAddr
	c.mu.RUnlock()
	if !haveProxy {
		if socks5Addr == "" {
			return fmt.Errorf("proxy listen address not configured")
		}
		srv, err := proxy.New(proxy.Config{SOCKS5Listen: socks5Addr, HTTPListen: httpAddr}, c.proxyDialerProvider, c.onLog)
		if err != nil {
			return err // bad/in-use listen addr — fail fast, nothing else built yet
		}
		c.mu.Lock()
		c.proxy = srv
		c.mu.Unlock()
	}

	// Proxy mode carries all traffic in-process through the netstack, so
	// there is no host kill switch to install. Clear any leftover kill
	// switch (runtime table + Linux preboot) so it can't block the tunnel's
	// handshake, and leave c.ks nil.
	clearLeftoverKillSwitch()

	// Build the in-tunnel DNS resolver list the same way tunnel mode does;
	// the netstack resolver uses these. Keep them as strings for the
	// TunnelConfig.DNS field. The netstack tunnel is IPv4-only (local addr
	// 10.2.0.2, allowed_ip 0.0.0.0/0), so an IPv6 resolver is unreachable
	// through it and would fail the connected-check DNS probe even on a
	// healthy tunnel — filter to IPv4 only.
	var dnsStrings []string
	for _, addr := range customDNS {
		if ip := net.ParseIP(addr); ip != nil && ip.To4() != nil {
			dnsStrings = append(dnsStrings, ip.String())
		}
	}
	if len(dnsStrings) == 0 {
		dnsStrings = []string{defaultTunnelDNS}
	}

	// Build the netstack tunnel for the requested protocol.
	if protocol == "stealth" {
		// Fetch client config for the correct stealth TCP port.
		stealthPort := stealth.DefaultStealthPort
		clientCfg, err := c.client.GetClientConfig(ctx)
		if err == nil && len(clientCfg.DefaultPorts.WireGuard.TCP) > 0 {
			stealthPort = clientCfg.DefaultPorts.WireGuard.TCP[0]
		}

		tun, err := newNetstackTunnel("stealth", c.onLog)
		if err != nil {
			return err
		}
		cfg := &TunnelConfig{
			PrivateKey: kp.WireGuardPrivateKey,
			PublicKey:  ps.X25519PublicKey,
			ServerIP:   ps.EntryIP,
			Port:       stealthPort,
			Address:    DefaultVPNAddress,
			DNS:        dnsStrings,
			Protocol:   "stealth",
		}
		if err := tun.Up(cfg); err != nil {
			tun.Close()
			return fmt.Errorf("bring up stealth proxy tunnel: %w", err)
		}
		c.mu.Lock()
		c.stealthMgr = tun
		c.proxyTun = tun
		c.mu.Unlock()
	} else {
		tun, err := newNetstackTunnel("wireguard", c.onLog)
		if err != nil {
			return err
		}
		cfg := &TunnelConfig{
			PrivateKey: kp.WireGuardPrivateKey,
			PublicKey:  ps.X25519PublicKey,
			Endpoint:   fmt.Sprintf("%s:51820", ps.EntryIP),
			Address:    DefaultVPNAddress,
			DNS:        dnsStrings,
			Protocol:   "wireguard",
		}
		if err := tun.Up(cfg); err != nil {
			tun.Close()
			return fmt.Errorf("bring up wireguard proxy tunnel: %w", err)
		}
		c.mu.Lock()
		c.wg = tun
		c.proxyTun = tun
		c.mu.Unlock()
	}

	// Connected-check: a non-zero WireGuard handshake plus a DNS lookup
	// through the tunnel, instead of the Local Agent that tunnel mode uses.
	// Smart mode passes 5s for the wireguard probe and 15s for stealth,
	// identical to tunnel mode.
	timeout := 15 * time.Second
	if len(laTimeouts) > 0 && laTimeouts[0] > 0 {
		timeout = laTimeouts[0]
	}
	if err := c.waitProxyConnected(ctx, timeout); err != nil {
		return fmt.Errorf("proxy connect: %w", err)
	}

	// Success — mirror the tunnel-mode Success block.
	var entryCountry string
	if server.IsSecureCore() {
		entryCountry = server.EntryCountry
	}
	c.mu.Lock()
	c.lastKeyPair = kp
	c.lastCert = cert
	c.info = ConnectionInfo{
		ServerName:    server.Name,
		ServerIP:      ps.EntryIP,
		ServerCountry: server.ExitCountry,
		EntryCountry:  entryCountry,
		ExitIP:        ps.ExitIP,
		ConnectedAt:   time.Now(),
		State:         StateConnected,
	}
	c.mu.Unlock()

	if c.onState != nil {
		c.onState(StateConnected)
	}

	// Port forwarding (proxy mode): obtain a port via NAT-PMP driven THROUGH
	// the netstack (the gateway 10.2.0.1 is unreachable from the host here),
	// and relay inbound traffic for that port to the user's local app. Rebuilt
	// per tunnel — reconnect and smart fallback replace proxyTun — so stop any
	// previous instances before creating new ones bound to the current netstack.
	if c.lastCertFeats.PortForwarding {
		c.mu.Lock()
		oldFwd := c.portFwd
		oldRelay := c.portRelay
		c.portFwd = nil
		c.portRelay = nil
		tun := c.proxyTun
		c.mu.Unlock()
		if oldFwd != nil {
			oldFwd.Stop()
		}
		if oldRelay != nil {
			oldRelay.Stop()
		}

		n := tun.Net()
		localV4 := tun.LocalV4()
		relayLog := c.onLog
		rel := proxy.NewRelay(nsListener{n: n, localV4: localV4}, proxy.HostDialerFunc(net.Dial), relayLog)
		tr := netstackNATPMP{dial: nsNATPMPDialer{n: n, localV4: localV4}, timeout: natPMPTimeout}
		pf := NewPortForwarderWithTransport(c.onLog, tr)
		pf.SetOnPort(func(p uint16, _ string) {
			if err := rel.Retarget(p); err != nil && c.onLog != nil {
				c.onLog(fmt.Sprintf("port-forward relay retarget %d: %v", p, err))
			}
		})
		// Prime once in case a grant landed before SetOnPort was registered.
		if err := rel.Retarget(pf.Port()); err != nil && c.onLog != nil {
			c.onLog(fmt.Sprintf("port-forward relay retarget %d: %v", pf.Port(), err))
		}

		c.mu.Lock()
		c.portFwd = pf
		c.portRelay = rel
		c.mu.Unlock()
	}

	return nil
}

// proxyProbeHost is resolved through the tunnel's DNS to confirm the tunnel
// is actually carrying traffic (the lookup also drives the first handshake).
var proxyProbeHost = "proton.me"

// waitProxyConnected blocks until the tunnel has a non-zero WireGuard
// handshake AND a DNS lookup through the tunnel succeeds, or the timeout
// elapses.
func (c *Connection) waitProxyConnected(ctx context.Context, timeout time.Duration) error {
	c.mu.RLock()
	tun := c.proxyTun
	c.mu.RUnlock()
	if tun == nil {
		return errors.New("proxy tunnel not initialized")
	}
	n := tun.Net()
	if n == nil {
		return errors.New("proxy tunnel has no network stack")
	}
	return waitProxyReady(ctx, timeout,
		func() (time.Time, error) {
			st, err := tun.Stats()
			if err != nil {
				return time.Time{}, err
			}
			return st.LastHandshake, nil
		},
		func(pctx context.Context) error {
			_, err := n.LookupContextHost(pctx, proxyProbeHost)
			return err
		})
}

// waitProxyReady is the testable core of the proxy connected-check. It polls
// on a short ticker until the deadline: each iteration it runs the DNS probe
// (which drives the WireGuard handshake) with a sub-timeout, and succeeds
// once the probe returns no error AND handshake reports a non-zero time. A
// probe failing before the handshake completes is expected, so it keeps
// trying until the deadline. It returns promptly on ctx cancellation.
func waitProxyReady(ctx context.Context, timeout time.Duration, handshake func() (time.Time, error), probe func(context.Context) error) error {
	deadline := time.Now().Add(timeout)
	deadlineTimer := time.NewTimer(timeout)
	defer deadlineTimer.Stop()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	ready := func() bool {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		probeTimeout := remaining
		if probeTimeout > 2*time.Second {
			probeTimeout = 2 * time.Second
		}
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		if err := probe(pctx); err != nil {
			return false
		}
		hs, err := handshake()
		if err != nil {
			return false
		}
		return !hs.IsZero()
	}

	// Try immediately, then on each tick until the deadline.
	if ready() {
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadlineTimer.C:
			return fmt.Errorf("tunnel did not establish within %s", timeout)
		case <-ticker.C:
			if ready() {
				return nil
			}
		}
	}
}

// SetKillSwitch enables or disables the kill switch on a live connection.
// Can be called while connected — takes effect immediately.
func (c *Connection) SetKillSwitch(enable bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if enable {
		if c.ks != nil {
			return nil // already enabled
		}
		// Need the server IP for the allow rule
		serverIP := net.ParseIP(c.info.ServerIP)
		if serverIP == nil {
			return fmt.Errorf("no active connection")
		}
		ks, err := newKillSwitch()
		if err != nil {
			return err
		}
		// Pre-resolve API hosts before locking down (F-1 fix — see doConnect)
		apiIPs, err := ResolveAPIHosts(c.client.BaseURL())
		if err != nil {
			log.Printf("kill switch: failed to pre-resolve API hosts: %v", err)
		}
		if err := ks.Enable(serverIP, apiIPs); err != nil {
			return err
		}
		// Mirror doConnect step 1.5: widen the kill switch to permit the live
		// tunnel interface. Without this, the macOS pf ruleset is
		// `block drop out quick all` with no `pass out on <utun>`, so every
		// in-tunnel packet is dropped and the connection black-holes while the
		// UI still shows Connected (the allowed WG keepalive keeps the handshake
		// healthy, so the monitor never reconnects). No-op on Linux (nft already
		// allows the fixed interface name) and in proxy mode (netstack has no OS
		// interface, so the name is "").
		if setter, ok := ks.(interface{ SetTunnelInterface(string) error }); ok {
			if name := c.activeTunnelName(); name != "" {
				if err := setter.SetTunnelInterface(name); err != nil {
					ks.Disable()
					return fmt.Errorf("kill switch: allow tunnel interface %s: %w", name, err)
				}
			}
		}
		c.ks = ks
		c.lastKillSwitch = true
	} else {
		if c.ks == nil {
			return nil // already disabled
		}
		c.ks.Disable()
		c.ks = nil
		c.lastKillSwitch = false
	}
	return nil
}

// EnableReconnect enables automatic reconnection with exponential backoff.
// Must be called before Connect. On disconnect due to error (not user-initiated),
// the connection will automatically retry.
func (c *Connection) EnableReconnect(enabled bool) {
	c.mu.Lock()
	c.reconnect = enabled
	c.mu.Unlock()
}

// Disconnect tears down the VPN connection (user-initiated).
// Stops any reconnection attempts.
func (c *Connection) Disconnect() error {
	c.mu.Lock()
	// Cancel any ongoing reconnection
	if c.reconnectCancel != nil {
		c.reconnectCancel()
		c.reconnectCancel = nil
	}
	c.mu.Unlock()

	c.setState(StateDisconnecting)

	err := c.teardown()
	// Close the local proxy server on full (user) disconnect regardless of
	// the teardown result — the listeners must go either way. No-op in
	// tunnel mode where c.proxy is nil.
	c.closeProxyServer()
	if err != nil {
		c.setError(err)
		return err
	}

	c.setState(StateDisconnected)
	return nil
}

// TriggerReconnect forces an immediate reconnection check.
// Called by the daemon when the system wakes from suspend.
func (c *Connection) TriggerReconnect() {
	if c.State() != StateConnected && c.State() != StateReconnecting {
		return
	}
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

// RefreshLANSnapshot re-installs the LAN snapshot into the VPN
// routing table. Called by the daemon's network-change handler after
// a link flap: when the physical NIC goes down, the kernel purges
// every route pointing at it from *every* table (including our
// custom VPN table), and when it comes back up the kernel only
// repopulates main — leaving LAN access broken even though the
// tunnel handshake is still healthy. A cheap, idempotent re-snapshot
// fixes it without forcing a full reconnect.
func (c *Connection) RefreshLANSnapshot() {
	c.mu.RLock()
	routes := c.routes
	c.mu.RUnlock()
	if routes == nil {
		return
	}
	routes.RefreshLAN()
}

// monitorConnection watches the WireGuard handshake and triggers
// reconnection if the tunnel goes stale. A cancelable context is always
// installed so Disconnect() can stop the monitor even when automatic
// reconnection is disabled.
func (c *Connection) monitorConnection() {
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.reconnectCancel = cancel
	reconnect := c.reconnect
	c.mu.Unlock()

	if !reconnect {
		// No monitoring needed, but keep the cancel installed so the
		// goroutine-free path stays consistent with the reconnect path.
		cancel()
		return
	}

	go func() {
		missedHandshakes := 0
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-c.wakeCh:
				// System just woke up — check immediately
				if c.State() != StateConnected {
					return
				}
				log.Printf("System resumed from sleep, checking connection...")
				if c.onLog != nil {
					c.onLog("System resumed from sleep, checking connection...")
				}
				// Wait for the network to come back (WiFi reconnect, DHCP, etc.)
				// then check whether the tunnel survived suspend.
				if !c.waitForNetwork(ctx, 15*time.Second) {
					log.Printf("Network not available after wake, triggering reconnect")
					c.setState(StateReconnecting)
					if c.onLog != nil {
						c.onLog("Network not available after wake, reconnecting...")
					}
					c.doReconnect(ctx)
					return
				}
				// WireGuard rekeys every ~120s by design, so a tunnel
				// whose last handshake is 60-120s old is perfectly
				// healthy. The threshold here must be longer than that
				// rekey interval, otherwise routine wake/network-change
				// pokes will tear down a working tunnel mid-cycle and
				// burn through Proton's cert API quota (HTTP 429 / err
				// 2028). 150s gives the rekey a 30s grace window.
				stats, err := c.Stats()
				if err != nil || time.Since(stats.LastHandshake) > 150*time.Second {
					log.Printf("Connection stale after wake (err=%v), triggering reconnect", err)
					c.setState(StateReconnecting)
					if c.onLog != nil {
						c.onLog("Connection stale after wake, reconnecting...")
					}
					c.doReconnect(ctx)
					return
				}
				log.Printf("Connection still healthy after wake")
				if c.onLog != nil {
					c.onLog("Connection still healthy after wake")
				}
				missedHandshakes = 0
			case <-ticker.C:
				if c.State() != StateConnected {
					return
				}
				stats, err := c.Stats()
				if err != nil {
					missedHandshakes++
				} else if time.Since(stats.LastHandshake) > 3*time.Minute {
					missedHandshakes++
				} else {
					missedHandshakes = 0
				}

				// If we've missed handshakes for 30s, trigger reconnect
				if missedHandshakes >= 3 {
					c.setState(StateReconnecting)
					if c.onLog != nil {
						c.onLog("Connection stale, reconnecting...")
					}
					c.doReconnect(ctx)
					return
				}
			}
		}
	}()
}

// doReconnect attempts to reconnect with exponential backoff.
// It retries indefinitely until the connection succeeds or the context
// is cancelled (user disconnect). A wake signal on wakeCh resets the
// backoff so reconnection is attempted immediately after resume.
func (c *Connection) doReconnect(ctx context.Context) {
	c.mu.RLock()
	server := c.lastServer
	certFeats := c.lastCertFeats
	ks := c.lastKillSwitch
	protocol := c.lastProtocol
	customDNS := c.lastCustomDNS
	c.mu.RUnlock()

	if server == nil {
		return
	}

	// Check if kill switch is active — if so, keep it during reconnection
	// to prevent traffic leaks.
	c.mu.RLock()
	hasKillSwitch := c.ks != nil
	c.mu.RUnlock()

	// Tear down the broken connection but preserve the kill switch
	log.Printf("Reconnect: tearing down stale connection (keepKillSwitch=%v)", hasKillSwitch)
	c.teardown(hasKillSwitch)
	log.Printf("Reconnect: teardown complete")

	backoff := 2 * time.Second
	maxBackoff := 2 * time.Minute
	// Wall-clock time of the last reconnectAttempt, used to enforce
	// minReconnectInterval regardless of how often wakeCh is poked.
	var lastAttempt time.Time

retryLoop:
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			// User-initiated disconnect — now fully tear down kill switch
			if hasKillSwitch {
				c.teardown()
			}
			c.setState(StateDisconnected)
			return
		default:
		}

		// Wait for the underlying network before burning an attempt
		log.Printf("Reconnect: waiting for network...")
		if !c.waitForNetwork(ctx, 30*time.Second) {
			log.Printf("Reconnect: network still not available, retrying wait...")
			continue
		}
		log.Printf("Reconnect: network is back")

		// Note: no API pinhole dance here anymore. The kill switch's
		// reconnect set was pre-seeded with resolved Proton API IPs at
		// Enable time, so the API is reachable via @pvpn_reconnect without
		// any DNS egress (pre-v0.2.1 F-1 fix).

		log.Printf("Reconnect attempt %d...", attempt)
		if c.onLog != nil {
			c.onLog(fmt.Sprintf("Reconnect attempt %d...", attempt))
		}

		lastAttempt = time.Now()
		err := c.reconnectAttempt(ctx, server, certFeats, ks, protocol, customDNS, hasKillSwitch)
		if err == nil {
			log.Printf("Reconnected successfully")
			if c.onLog != nil {
				c.onLog("Reconnected successfully")
			}
			c.monitorConnection()
			return
		}
		log.Printf("Reconnect attempt %d failed: %v", attempt, err)

		// If Proton is rate-limiting cert issuance (HTTP 429 / err 2028),
		// the next attempt in seconds will fail too — and every one of
		// those failed attempts pushes the cooldown further out. Sleep
		// long enough that the quota window closes before we try again.
		// We also don't honor the wakeCh shortcut here: a wake during
		// the cooldown means a netlink event fired, not the user
		// reconnecting, and skipping the wait would just re-trip the
		// limiter.
		wait := backoff
		if isCertRateLimit(err) {
			// Prefer the cooldown the API actually asked for; fall back
			// to 5 minutes when it gave no hint.
			wait = api.RetryAfter(err)
			if wait < certRateLimitCooldown {
				wait = certRateLimitCooldown
			}
			log.Printf("Reconnect: cert API is rate-limiting us, waiting %s before retry", wait)
			if c.onLog != nil {
				c.onLog(fmt.Sprintf("Cert API rate-limited, waiting %s...", wait.Round(time.Second)))
			}
		}

		// Wait for the backoff. A wake signal may shorten the wait, but
		// never below minReconnectInterval and never while rate-limited.
		//
		// Before v0.3.x a wake reset the backoff to 2s and retried
		// immediately. Every netlink event pokes wakeCh, and every retry
		// mints a fresh keypair + certificate — so a laptop in modern
		// standby, whose WiFi associates and drops all night, issued a
		// cert request per flap and walked straight into a 2028. The
		// floor below is what stops that.
		if !isCertRateLimit(err) {
			select {
			case <-ctx.Done():
				if hasKillSwitch {
					c.teardown()
				}
				c.setState(StateDisconnected)
				return
			case <-c.wakeCh:
				// Honor the wake, but keep a hard floor between attempts.
				if since := time.Since(lastAttempt); since < minReconnectInterval {
					select {
					case <-ctx.Done():
						if hasKillSwitch {
							c.teardown()
						}
						c.setState(StateDisconnected)
						return
					case <-time.After(minReconnectInterval - since):
					}
				}
				// Do NOT reset the backoff: a netlink event is not
				// evidence that the failure has cleared.
				backoff = nextBackoff(backoff, maxBackoff)
				continue retryLoop
			case <-time.After(wait):
			}
		} else {
			// Rate-limited: ignore wake pokes entirely and wait it out.
			select {
			case <-ctx.Done():
				if hasKillSwitch {
					c.teardown()
				}
				c.setState(StateDisconnected)
				return
			case <-time.After(wait):
			}
		}

		backoff = nextBackoff(backoff, maxBackoff)
	}
}

// isCertRateLimit reports whether err is Proton's "too many certificates
// generated" response (API code 2028 / HTTP 429), regardless of how
// many wrap layers it's been through (request cert: max retries
// exceeded: ...).
func isCertRateLimit(err error) bool {
	return api.IsRateLimit(err)
}

const (
	// minReconnectInterval is the hard floor between two reconnect
	// attempts. Each attempt costs a fresh Proton certificate, which is
	// the most aggressively rate-limited call the client makes, so no
	// amount of netlink churn may drive attempts faster than this.
	minReconnectInterval = 30 * time.Second

	// certRateLimitCooldown is the minimum pause after the cert API
	// rate-limits us, used when the response carries no Retry-After.
	certRateLimitCooldown = 5 * time.Minute
)

// reconnectAttempt performs a single reconnect attempt: generate keys,
// request a cert, and call doConnect. Returns nil on success. On error
// it tears down any partial state (preserving the kill switch). It is
// split out from doReconnect so the outer backoff loop reads linearly
// without goto.
func (c *Connection) reconnectAttempt(ctx context.Context, server *api.LogicalServer, certFeats api.CertificateFeatures, ks bool, protocol string, customDNS []string, hasKillSwitch bool) error {
	// Reuse the existing certificate when it still has life in it.
	// Certificates are valid for 7 days and are not tied to a server, so
	// a reconnect after a wake or a link flap needs no API call at all —
	// which means a rate-limited or unreachable API no longer prevents
	// the tunnel from coming back.
	kp, cert := c.reusableCredentials()
	reused := kp != nil

	if !reused {
		var err error
		kp, err = api.GenerateKeyPair()
		if err != nil {
			return fmt.Errorf("keygen: %w", err)
		}

		cert, err = c.client.RequestCert(ctx, kp, certFeats)
		if err != nil {
			return fmt.Errorf("request cert: %w", err)
		}
	} else {
		log.Printf("Reconnect: reusing certificate (valid for %s)",
			time.Until(cert.ExpiresAt()).Round(time.Minute))
	}

	// Call doConnect directly — NOT connectWithProtocol — so we
	// control state ourselves. connectWithProtocol would broadcast
	// StateDisconnected on every failed attempt, confusing the TUI.
	c.mu.Lock()
	c.protocol = protocol
	c.mu.Unlock()

	if err := c.doConnect(ctx, server, kp, cert, certFeats, ks, protocol, customDNS, 15*time.Second); err != nil {
		// Clean up partial state from failed attempt, keep kill switch
		c.teardown(hasKillSwitch)
		// If the reused certificate is what the server rejected, drop it
		// so the next attempt mints a fresh one rather than replaying a
		// bad credential forever.
		if reused {
			c.invalidateCredentials()
		}
		return err
	}

	// Refresh the pinned API IPs now that the tunnel is up and in-tunnel
	// DNS can return the current set. Best-effort — if it fails, we still
	// have the pre-seeded IPs from the original Enable call.
	if hasKillSwitch {
		c.mu.RLock()
		activeKS := c.ks
		c.mu.RUnlock()
		if activeKS != nil {
			if ips, err := ResolveAPIHosts(c.client.BaseURL()); err == nil {
				_ = activeKS.RefreshAPIIPs(ips)
			}
		}
	}
	return nil
}

// certReuseMargin is how much validity a certificate must have left
// before a reconnect will reuse it rather than request a new one.
const certReuseMargin = 15 * time.Minute

// reusableCredentials returns the stored keypair and certificate when the
// certificate still has more than certReuseMargin of validity left.
// Returns (nil, nil) when a fresh certificate is needed.
func (c *Connection) reusableCredentials() (*api.KeyPair, *api.CertificateResponse) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.lastKeyPair == nil || c.lastCert == nil {
		return nil, nil
	}
	if c.lastCert.ExpirationTime <= 0 {
		return nil, nil
	}
	if time.Now().After(c.lastCert.ExpiresAt().Add(-certReuseMargin)) {
		return nil, nil
	}
	return c.lastKeyPair, c.lastCert
}

// invalidateCredentials forgets the stored certificate so the next
// reconnect attempt requests a fresh one.
func (c *Connection) invalidateCredentials() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastKeyPair = nil
	c.lastCert = nil
}

// nextBackoff doubles the current backoff duration, capped at cap.
// Extracted for unit testing.
func nextBackoff(current, ceiling time.Duration) time.Duration {
	next := current * 2
	if next > ceiling {
		return ceiling
	}
	return next
}

// waitForNetwork is a thin method wrapper around WaitForDefaultRoute so the
// reconnect loop reads naturally. See WaitForDefaultRoute for semantics.
func (c *Connection) waitForNetwork(ctx context.Context, timeout time.Duration) bool {
	return WaitForDefaultRoute(ctx, timeout)
}

// Stats returns the current WireGuard peer statistics.
func (c *Connection) Stats() (*PeerStats, error) {
	c.mu.RLock()
	wg := c.wg
	sm := c.stealthMgr
	c.mu.RUnlock()

	if sm != nil {
		return sm.Stats()
	}
	if wg != nil {
		return wg.Stats()
	}
	return nil, fmt.Errorf("not connected")
}

// teardown reverses all connection steps in reverse order.
// If keepKillSwitch is true, the kill switch rules are left active so traffic
// cannot leak during reconnection.
func (c *Connection) teardown(keepKillSwitch ...bool) error {
	preserveKS := len(keepKillSwitch) > 0 && keepKillSwitch[0]

	c.mu.Lock()
	pf := c.portFwd
	c.portFwd = nil
	rel := c.portRelay
	c.portRelay = nil
	la := c.la
	ks := c.ks
	routes := c.routes
	wg := c.wg
	sm := c.stealthMgr
	dnsBackend := c.dnsBackend
	ifIndex := c.tunnelIfIndex()
	// Only revert sysctl hardening on FULL teardown (user disconnect
	// or fatal error). Reconnect keeps the kill switch AND keeps the
	// sysctl hardening so there is never a window where the tunnel IP
	// can be ARP-probed on the physical NIC.
	var sysctl *sysctlHardener
	if !preserveKS {
		sysctl = c.sysctl
		c.sysctl = nil
	}
	c.mu.Unlock()

	var firstErr error

	// Stop port forwarding first (it uses the tunnel), then the relay — so no
	// new port is reported into a relay that's going away.
	if pf != nil {
		pf.Stop()
	}
	if rel != nil {
		rel.Stop()
	}

	// Reverse order: local agent -> kill switch -> DNS -> routes -> tunnel

	if la != nil {
		la.Close()
		c.mu.Lock()
		c.la = nil
		c.mu.Unlock()
	}

	if ks != nil && !preserveKS {
		if err := ks.Disable(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("disable kill switch: %w", err)
		}
		c.mu.Lock()
		c.ks = nil
		c.mu.Unlock()
	}

	if ifIndex > 0 && dnsBackend != nil {
		if err := dnsBackend.RevertDNS(ifIndex); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("revert DNS: %w", err)
		}
	}

	if routes != nil {
		if err := routes.Down(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("teardown routes: %w", err)
		}
		c.mu.Lock()
		c.routes = nil
		c.mu.Unlock()
	}

	if sm != nil {
		if err := sm.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("teardown stealth: %w", err)
		}
		c.mu.Lock()
		c.stealthMgr = nil
		c.mu.Unlock()
	}

	if wg != nil {
		if err := wg.Down(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("teardown wireguard: %w", err)
		}
		wg.Close()
		c.mu.Lock()
		c.wg = nil
		c.mu.Unlock()
	}

	// The proxy tunnel is the same object already closed via c.wg or
	// c.stealthMgr above; just drop the reference. Safe in tunnel mode
	// where proxyTun is already nil.
	c.mu.Lock()
	c.proxyTun = nil
	c.mu.Unlock()

	// Revert sysctl hardening last — after the tunnel interface is
	// gone — so there is no window where the kernel accepts ARP for
	// the old tunnel IP while the interface still technically exists.
	if sysctl != nil {
		sysctl.Revert()
	}

	return firstErr
}

// closeProxyServer closes and clears the local proxy listener server. Used
// on full teardown only (user disconnect or overall connect failure); it is
// NOT called from teardown(), so the listeners stay bound across reconnects.
func (c *Connection) closeProxyServer() {
	c.mu.Lock()
	p := c.proxy
	c.proxy = nil
	c.mu.Unlock()
	if p != nil {
		_ = p.Close()
	}
}

// ForwardedPort returns the currently assigned external port (0 if none).
func (c *Connection) ForwardedPort() uint16 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.portFwd != nil {
		return c.portFwd.Port()
	}
	return 0
}

// ForwardedProtocols returns which protocols the live mapping covers
// ("TCP+UDP" or "UDP"), or "" when there is no mapping.
func (c *Connection) ForwardedProtocols() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.portFwd != nil {
		return c.portFwd.Protocols()
	}
	return ""
}

// PortForwardLocalStatus reports the proxy-mode relay's local-delivery
// health (proxy.StatusRelaying / StatusNoLocalListener), or "" when there
// is no relay (tunnel mode, or no port forwarding).
func (c *Connection) PortForwardLocalStatus() string {
	c.mu.RLock()
	rel := c.portRelay
	c.mu.RUnlock()
	if rel == nil {
		return ""
	}
	return rel.LocalStatus()
}

func (c *Connection) setState(state State) {
	c.mu.Lock()
	c.info.State = state
	c.info.LastError = nil
	c.mu.Unlock()

	if c.onState != nil {
		c.onState(state)
	}
}

func (c *Connection) setError(err error) {
	c.mu.Lock()
	c.info.State = StateError
	c.info.LastError = err
	c.mu.Unlock()

	if c.onState != nil {
		c.onState(StateError)
	}
}
