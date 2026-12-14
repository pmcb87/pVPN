//go:build darwin

package vpn

import (
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"

	"github.com/YourDoritos/pvpn/internal/stealth"
)

// darwinUtunTunnel is a full-tunnel Tunnel backed by wireguard-go running on a
// real macOS utun interface. Unlike the netstack tunnel (proxy mode), it owns
// an OS network interface that the darwin router/DNS/kill-switch act on.
type darwinUtunTunnel struct {
	tunDev  tun.Device
	wgDev   *device.Device
	bind    conn.Bind
	ifName  string
	ifIndex int
	onLog   func(string)
}

var _ Tunnel = (*darwinUtunTunnel)(nil)

func (t *darwinUtunTunnel) log(format string, args ...any) {
	if t.onLog != nil {
		t.onLog(fmt.Sprintf(format, args...))
	}
}

// Up creates a utun device, assigns its address, and brings up wireguard-go.
func (t *darwinUtunTunnel) Up(cfg *TunnelConfig) error {
	// Conflict guard (§8.6): refuse if another VPN already owns the default route.
	if other := conflictingUtun(""); other != "" {
		return fmt.Errorf("Another VPN is active on %s. Disconnect it, or use proxy mode.", other)
	}

	mtu := cfg.MTU
	if mtu == 0 {
		mtu = defaultWireGuardMTU
		if cfg.Protocol == "stealth" {
			mtu = stealth.DefaultMTU
		}
	}

	// CreateTUN("utun", mtu) auto-assigns a utunN name; Name() returns it.
	tunDev, err := tun.CreateTUN("utun", mtu)
	if err != nil {
		return fmt.Errorf("create utun: %w", err)
	}
	name, err := tunDev.Name()
	if err != nil {
		_ = tunDev.Close()
		return fmt.Errorf("resolve utun name: %w", err)
	}
	t.tunDev = tunDev
	t.ifName = name
	if iface, err := net.InterfaceByName(name); err == nil {
		t.ifIndex = iface.Index
	}

	// wireguard-go's darwin TUN does not assign the interface address; do it
	// with ifconfig (10.2.0.2 peer 10.2.0.1). Derive the local addr from
	// cfg.Address (strip the /32), falling back to the Proton default.
	local := strings.TrimSpace(cfg.Address)
	if i := strings.IndexByte(local, '/'); i >= 0 {
		local = local[:i]
	}
	if local == "" {
		local = "10.2.0.2"
	}
	const peer = defaultTunnelDNS // 10.2.0.1
	if err := exec.Command("ifconfig", name, "inet", local, peer, "up").Run(); err != nil {
		_ = t.cleanup()
		return fmt.Errorf("assign %s address: %w", name, err)
	}
	// CreateTUN already applies the MTU on darwin; set it again best-effort in
	// case ifconfig's inet form reset it.
	_ = exec.Command("ifconfig", name, "mtu", strconv.Itoa(mtu)).Run()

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
	t.bind = bind

	// buildNetstackIpc omits fwmark (no socket to mark here either; spec §6.2:
	// the host route to the server prevents loops), sets allowed_ip=0.0.0.0/0,
	// keepalive, and picks the stealth endpoint.
	uapi, err := buildNetstackIpc(cfg)
	if err != nil {
		_ = t.cleanup()
		return err
	}

	wgDev := device.NewDevice(tunDev, bind, device.NewLogger(device.LogLevelError, "wg-utun: "))
	t.wgDev = wgDev

	if err := wgDev.IpcSet(uapi); err != nil {
		_ = t.cleanup()
		return fmt.Errorf("configure wireguard-go: %w", err)
	}
	if err := wgDev.Up(); err != nil {
		_ = t.cleanup()
		return fmt.Errorf("bring up wireguard-go device: %w", err)
	}
	t.log("utun tunnel up on %s (mtu %d, protocol %s)", name, mtu, cfg.Protocol)
	return nil
}

// Down tears the tunnel down.
func (t *darwinUtunTunnel) Down() error { return t.cleanup() }

// Close releases all resources.
func (t *darwinUtunTunnel) Close() error { return t.cleanup() }

// Stats reads peer counters from wireguard-go's UAPI.
func (t *darwinUtunTunnel) Stats() (*PeerStats, error) {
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

// InterfaceName returns the utunN name (empty before Up).
func (t *darwinUtunTunnel) InterfaceName() string { return t.ifName }

// IfIndex returns the OS interface index (0 before Up).
func (t *darwinUtunTunnel) IfIndex() int { return t.ifIndex }

// cleanup is idempotent.
func (t *darwinUtunTunnel) cleanup() error {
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

	// wgDev.Close() closes the TUN device itself; only close it directly if no
	// wireguard device took ownership.
	if t.tunDev != nil {
		if !ownedByDevice {
			if err := t.tunDev.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		t.tunDev = nil
	}

	// Destroy the interface best-effort so a utunN does not linger (closing the
	// fd usually tears it down already).
	if t.ifName != "" {
		_ = exec.Command("ifconfig", t.ifName, "destroy").Run()
		t.ifName = ""
		t.ifIndex = 0
	}
	return firstErr
}

// newTunnel returns an empty darwin utun tunnel; the device is built in Up
// (protocol is taken from TunnelConfig at that point, like the netstack tunnel).
func newTunnel(protocol string, onLog func(string)) (Tunnel, error) {
	_ = protocol
	return &darwinUtunTunnel{onLog: onLog}, nil
}
