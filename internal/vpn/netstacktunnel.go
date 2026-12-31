package vpn

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"github.com/YourDoritos/pvpn/internal/stealth"
)

const (
	defaultWireGuardMTU = 1420
	defaultTunnelDNS    = "10.2.0.1"
	netstackCloseWait   = 5 * time.Second
)

// netstackTunnel is a Tunnel backed by wireguard-go running on a gVisor
// netstack. There is no OS network interface; callers dial through Net().
type netstackTunnel struct {
	// mu guards the teardown-mutable handles (wgDev, net, bind, tunDev) so a
	// concurrent reader — the monitor's ~10s Stats() poll, or a dialer via
	// Net() — cannot observe a field mid-nil during Down()/cleanup() and
	// nil-deref. localV4/onLog are set once in Up and never cleared.
	mu      sync.Mutex
	tunDev  tun.Device
	wgDev   *device.Device
	net     *netstack.Net
	bind    conn.Bind
	localV4 netip.Addr // tunnel's own IPv4 address (10.2.0.2), for source binding
	onLog   func(string)
}

var _ Tunnel = (*netstackTunnel)(nil)

// newNetstackTunnel returns an empty tunnel; the device is built in Up.
func newNetstackTunnel(protocol string, onLog func(string)) (*netstackTunnel, error) {
	_ = protocol // protocol is taken from TunnelConfig at Up time
	return &netstackTunnel{onLog: onLog}, nil
}

func (t *netstackTunnel) log(format string, args ...any) {
	if t.onLog != nil {
		t.onLog(fmt.Sprintf(format, args...))
	}
}

// Up creates the netstack device and brings up wireguard-go on it.
func (t *netstackTunnel) Up(cfg *TunnelConfig) error {
	mtu := cfg.MTU
	if mtu == 0 {
		if cfg.Protocol == "stealth" {
			mtu = stealth.DefaultMTU
		} else {
			mtu = defaultWireGuardMTU
		}
	}

	prefix, err := netip.ParsePrefix(cfg.Address)
	if err != nil {
		return fmt.Errorf("parse address %q: %w", cfg.Address, err)
	}
	local := prefix.Addr()

	var dns []netip.Addr
	for _, s := range cfg.DNS {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return fmt.Errorf("parse DNS %q: %w", s, err)
		}
		dns = append(dns, a)
	}
	if len(dns) == 0 {
		dns = []netip.Addr{netip.MustParseAddr(defaultTunnelDNS)}
	}

	uapi, err := buildNetstackIpc(cfg)
	if err != nil {
		return err
	}

	tunDev, netDev, err := netstack.CreateNetTUN([]netip.Addr{local}, dns, mtu)
	if err != nil {
		return fmt.Errorf("create netstack TUN: %w", err)
	}

	var bind conn.Bind
	if cfg.Protocol == "stealth" {
		port := cfg.Port
		if port == 0 {
			port = stealth.DefaultStealthPort
		}
		sni := cfg.SNI
		if sni == "" {
			sni = stealth.GenerateSNI(cfg.ServerIP)
		}
		bind = stealth.NewTLSBind(cfg.ServerIP, port, sni)
	} else {
		bind = conn.NewDefaultBind()
	}

	wgDev := device.NewDevice(tunDev, bind, device.NewLogger(device.LogLevelError, "wg-proxy: "))

	t.mu.Lock()
	t.tunDev, t.wgDev, t.net, t.bind, t.localV4 = tunDev, wgDev, netDev, bind, local
	t.mu.Unlock()

	if err := wgDev.IpcSet(uapi); err != nil {
		_ = t.cleanup()
		return fmt.Errorf("configure wireguard-go: %w", err)
	}
	if err := wgDev.Up(); err != nil {
		_ = t.cleanup()
		return fmt.Errorf("bring up wireguard-go device: %w", err)
	}
	t.log("netstack tunnel up (mtu %d, protocol %s)", mtu, cfg.Protocol)
	return nil
}

// Net returns the netstack handle to dial through (nil before Up or after
// teardown). Guarded so a dialer cannot race cleanup() niling the field.
func (t *netstackTunnel) Net() *netstack.Net {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.net
}

// LocalV4 returns the tunnel's own IPv4 address (zero value before Up). It is
// used as the source address when binding tunnel-side UDP sockets, so gVisor
// can resolve a route for an unconnected WriteTo.
func (t *netstackTunnel) LocalV4() netip.Addr { return t.localV4 }

// Down tears the tunnel down.
func (t *netstackTunnel) Down() error { return t.cleanup() }

// Close releases all resources.
func (t *netstackTunnel) Close() error { return t.cleanup() }

// Stats reads peer counters from wireguard-go's UAPI.
func (t *netstackTunnel) Stats() (*PeerStats, error) {
	// Snapshot the device under the lock so a concurrent cleanup() niling
	// t.wgDev cannot turn the check-then-deref below into a nil-pointer panic
	// (the monitor polls Stats() every ~10s while Disconnect runs cleanup on
	// another goroutine). A device closed after this point just makes
	// IpcGetOperation return an error, not crash.
	t.mu.Lock()
	dev := t.wgDev
	t.mu.Unlock()
	if dev == nil {
		return nil, fmt.Errorf("not connected")
	}
	var buf strings.Builder
	if err := dev.IpcGetOperation(&buf); err != nil {
		return nil, fmt.Errorf("ipc get: %w", err)
	}
	st := &PeerStats{}
	for _, line := range strings.Split(buf.String(), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "rx_bytes":
			_, _ = fmt.Sscanf(v, "%d", &st.RxBytes)
		case "tx_bytes":
			_, _ = fmt.Sscanf(v, "%d", &st.TxBytes)
		case "last_handshake_time_sec":
			var sec int64
			_, _ = fmt.Sscanf(v, "%d", &sec)
			if sec > 0 {
				st.LastHandshake = time.Unix(sec, 0)
			}
		}
	}
	return st, nil
}

// InterfaceName is empty: netstack has no OS interface.
func (t *netstackTunnel) InterfaceName() string { return "" }

// IfIndex is 0: netstack has no OS interface.
func (t *netstackTunnel) IfIndex() int { return 0 }

// cleanup is idempotent.
func (t *netstackTunnel) cleanup() error {
	// Snapshot and clear the handles under the lock so concurrent readers
	// (Stats/Net) see a consistent all-or-nothing teardown, then do the
	// blocking closes OUTSIDE the lock (wgDev.Close waits for workers; holding
	// the lock across it would stall Stats/Net for up to netstackCloseWait).
	t.mu.Lock()
	bind := t.bind
	wgDev := t.wgDev
	tunDev := t.tunDev
	t.bind = nil
	t.wgDev = nil
	t.net = nil
	t.tunDev = nil
	t.mu.Unlock()

	var firstErr error

	// Close the bind first to unblock readers (e.g. stuck TLS reads) before
	// wgDev.Close() waits for its workers.
	if bind != nil {
		if err := bind.Close(); err != nil {
			firstErr = err
		}
	}

	ownedByDevice := wgDev != nil
	if wgDev != nil {
		done := make(chan struct{})
		go func() {
			wgDev.Close()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(netstackCloseWait):
			t.log("wireguard device close timed out")
		}
	}

	// wgDev.Close() closes the TUN device itself; closing it again panics in
	// netstack. Only close it directly if no wireguard device took ownership.
	if tunDev != nil && !ownedByDevice {
		if err := tunDev.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// buildNetstackIpc builds the wireguard-go UAPI config (no fwmark: there is
// no socket to mark in netstack mode).
func buildNetstackIpc(cfg *TunnelConfig) (string, error) {
	priv, err := b64ToHex(cfg.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("private key: %w", err)
	}
	pub, err := b64ToHex(cfg.PublicKey)
	if err != nil {
		return "", fmt.Errorf("public key: %w", err)
	}
	endpoint := cfg.Endpoint
	if cfg.Protocol == "stealth" {
		port := cfg.Port
		if port == 0 {
			port = stealth.DefaultStealthPort
		}
		endpoint = fmt.Sprintf("%s:%d", cfg.ServerIP, port)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "private_key=%s\n", priv)
	fmt.Fprintf(&b, "public_key=%s\n", pub)
	fmt.Fprintf(&b, "endpoint=%s\n", endpoint)
	fmt.Fprintf(&b, "allowed_ip=0.0.0.0/0\n")
	fmt.Fprintf(&b, "persistent_keepalive_interval=25\n")
	return b.String(), nil
}

// b64ToHex converts a base64 32-byte key to the hex form UAPI expects.
func b64ToHex(s string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", fmt.Errorf("decode base64: %w", err)
	}
	if len(raw) != 32 {
		return "", fmt.Errorf("key must be 32 bytes, got %d", len(raw))
	}
	return hex.EncodeToString(raw), nil
}
