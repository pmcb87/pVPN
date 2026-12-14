package vpn

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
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

	t.tunDev, t.wgDev, t.net, t.bind, t.localV4 = tunDev, wgDev, netDev, bind, local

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

// Net returns the netstack handle to dial through (nil before Up).
func (t *netstackTunnel) Net() *netstack.Net { return t.net }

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
	if t.wgDev == nil {
		return nil, fmt.Errorf("not connected")
	}
	var buf strings.Builder
	if err := t.wgDev.IpcGetOperation(&buf); err != nil {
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
	var firstErr error

	// Close the bind first to unblock readers (e.g. stuck TLS reads) before
	// wgDev.Close() waits for its workers.
	if t.bind != nil {
		if err := t.bind.Close(); err != nil {
			firstErr = err
		}
		t.bind = nil
	}

	ownedByDevice := t.wgDev != nil
	if t.wgDev != nil {
		wgDev := t.wgDev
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
		t.wgDev = nil
	}

	// wgDev.Close() closes the TUN device itself; closing it again panics in
	// netstack. Only close it directly if no wireguard device took ownership.
	if t.tunDev != nil {
		if !ownedByDevice {
			if err := t.tunDev.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		t.tunDev = nil
	}
	t.net = nil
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
