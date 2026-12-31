package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/vpn"
)

// fillLiveStats surfaces the cached probe fields.
func TestFillLiveStatsSurfacesIPs(t *testing.T) {
	d := &Daemon{}
	d.yourIP = "72.14.201.205"
	d.vpnIP = "185.98.169.79"
	d.yourIPPreConnect = true
	d.ipProbing = true

	var data ipc.StatusData
	data.Mode = "tunnel"
	d.fillLiveStats(&data, "79.127.185.164", 0)

	if data.YourIP != "72.14.201.205" || data.VPNIP != "185.98.169.79" {
		t.Errorf("IPs not surfaced: %+v", data)
	}
	if !data.YourIPPreConnect || !data.IPProbing {
		t.Errorf("flags not surfaced: %+v", data)
	}
	if data.ExitIP != "79.127.185.164" {
		t.Errorf("exit IP (back-compat) dropped: %+v", data)
	}
	if !data.IPStats {
		t.Errorf("IPStats not set (daemon must advertise IP-row support): %+v", data)
	}
}

// Pre-connect capture (tunnel) records the real IP and marks it pre-connect.
func TestCaptureYourIPPreConnect(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil }
	d.captureYourIPPreConnect("tunnel")
	if d.yourIP != "72.14.201.205" || !d.yourIPPreConnect {
		t.Errorf("pre-connect capture = %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// Pre-connect capture in proxy mode records the real IP but sets NO
// "(before connect)" marker (proxy host traffic stays direct).
func TestCaptureYourIPPreConnectProxyNoMarker(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil }
	d.captureYourIPPreConnect("proxy")
	if d.yourIP != "72.14.201.205" || d.yourIPPreConnect {
		t.Errorf("proxy capture = %q preConnect=%v (want no marker)", d.yourIP, d.yourIPPreConnect)
	}
}

// A failing capture leaves yourIP empty.
func TestCaptureYourIPPreConnectFailureLeavesEmpty(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.locate = func(ctx context.Context) (string, error) { return "", context.DeadlineExceeded }
	d.captureYourIPPreConnect("tunnel")
	if d.yourIP != "" || d.yourIPPreConnect {
		t.Errorf("expected empty, got %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// Capture must not clobber an already-set (live) yourIP.
func TestCaptureYourIPPreConnectDoesNotClobber(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.yourIP = "live.value"
	d.locate = func(ctx context.Context) (string, error) { return "stale.value", nil }
	d.captureYourIPPreConnect("tunnel")
	if d.yourIP != "live.value" || d.yourIPPreConnect {
		t.Errorf("clobbered live value: %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// Proxy mode: yourIP from the direct probe (clears pre-connect), vpnIP from the
// via-netstack probe; returns true when a value was stored.
func TestProbeIPsOnceProxyMode(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.yourIP, d.yourIPPreConnect = "pre.connect.ip", true
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil }
	d.locateVia = func(ctx context.Context, _ *vpn.Connection) (string, error) { return "185.98.169.79", nil }

	if !d.probeIPsOnce(d.conn, "proxy") {
		t.Error("probeIPsOnce(proxy) = false, want true")
	}
	if d.yourIP != "72.14.201.205" || d.yourIPPreConnect {
		t.Errorf("proxy yourIP = %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
	if d.vpnIP != "185.98.169.79" {
		t.Errorf("proxy vpnIP = %q", d.vpnIP)
	}
}

// Tunnel mode: vpnIP from the direct (tunneled) probe; yourIP keeps the
// pre-connect capture; via-netstack probe is NOT called.
func TestProbeIPsOnceTunnelMode(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.yourIP, d.yourIPPreConnect = "pre.connect.ip", true
	d.locate = func(ctx context.Context) (string, error) { return "185.98.169.79", nil }
	d.locateVia = func(ctx context.Context, _ *vpn.Connection) (string, error) {
		t.Fatal("locateVia must not be called in tunnel mode")
		return "", nil
	}

	if !d.probeIPsOnce(d.conn, "tunnel") {
		t.Error("probeIPsOnce(tunnel) = false, want true")
	}
	if d.vpnIP != "185.98.169.79" {
		t.Errorf("tunnel vpnIP = %q", d.vpnIP)
	}
	if d.yourIP != "pre.connect.ip" || !d.yourIPPreConnect {
		t.Errorf("tunnel yourIP changed: %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// Tunnel mode must reject a direct-probe result equal to the captured real IP:
// that is what a probe egressing the physical NIC during a reconnect returns, and
// it must never be shown as the VPN IP.
func TestProbeIPsOnceTunnelRejectsRealIP(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.yourIP, d.yourIPPreConnect = "72.14.201.205", true
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil } // leaked real IP

	if d.probeIPsOnce(d.conn, "tunnel") {
		t.Error("probeIPsOnce stored the leaked real IP as the VPN IP")
	}
	if d.vpnIP != "" {
		t.Errorf("vpnIP = %q, want empty (leaked real IP rejected)", d.vpnIP)
	}
}

// Tunnel mode must fail closed when the connection is not up at store time, so an
// in-flight probe that completes during a teardown can't write the real IP.
func TestProbeIPsOnceTunnelFailsClosedWhenDown(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.stateOf = func(*vpn.Connection) vpn.State { return vpn.StateReconnecting }
	d.locate = func(ctx context.Context) (string, error) { return "185.98.169.79", nil }

	if d.probeIPsOnce(d.conn, "tunnel") {
		t.Error("probeIPsOnce stored a value while the tunnel was down")
	}
	if d.vpnIP != "" {
		t.Errorf("vpnIP = %q, want empty (tunnel down)", d.vpnIP)
	}
}

// A failed probe leaves the prior value and self-heals on the next call.
func TestProbeIPsSelfHeal(t *testing.T) {
	d := newProbeTestDaemon(t)
	calls := 0
	d.locate = func(ctx context.Context) (string, error) {
		calls++
		if calls == 1 {
			return "", context.DeadlineExceeded
		}
		return "185.98.169.79", nil
	}
	if d.probeIPsOnce(d.conn, "tunnel") {
		t.Error("first probe returned true despite a failed read")
	}
	if d.vpnIP != "" {
		t.Errorf("after fail vpnIP = %q, want empty", d.vpnIP)
	}
	if !d.probeIPsOnce(d.conn, "tunnel") {
		t.Error("heal probe returned false")
	}
	if d.vpnIP != "185.98.169.79" {
		t.Errorf("after heal vpnIP = %q", d.vpnIP)
	}
}

// acceptTunnelVPNIP: reject empty and a value equal to the captured real IP.
func TestAcceptTunnelVPNIP(t *testing.T) {
	cases := []struct {
		probed, real string
		want         bool
	}{
		{"185.98.169.79", "72.14.201.205", true},  // genuine VPN IP
		{"72.14.201.205", "72.14.201.205", false}, // leaked real IP
		{"", "72.14.201.205", false},              // empty
		{"185.98.169.79", "", true},               // no reference real IP
	}
	for _, c := range cases {
		if got := acceptTunnelVPNIP(c.probed, c.real); got != c.want {
			t.Errorf("acceptTunnelVPNIP(%q,%q) = %v, want %v", c.probed, c.real, got, c.want)
		}
	}
}

// dueForProbe: quick-retry window before settling, then the self-heal interval.
func TestDueForProbe(t *testing.T) {
	cases := []struct {
		name       string
		settled    bool
		quickTries int
		since      time.Duration
		want       bool
	}{
		{"settled, too soon", true, 0, ipProbeInterval - time.Second, false},
		{"settled, due", true, 0, ipProbeInterval, true},
		{"initial, backoff not elapsed", false, 0, ipInitialProbeBackoff - time.Second, false},
		{"initial, retry due", false, 1, ipInitialProbeBackoff, true},
		// Quick window spent without a value: fall through to the self-heal
		// cadence so a run of initial failures still recovers.
		{"exhausted, interval elapsed", false, ipInitialProbeTries, ipProbeInterval, true},
		{"exhausted, interval not elapsed", false, ipInitialProbeTries, ipProbeInterval - time.Second, false},
	}
	for _, c := range cases {
		if got := dueForProbe(c.settled, c.quickTries, c.since); got != c.want {
			t.Errorf("%s: dueForProbe(%v,%d,%s) = %v, want %v", c.name, c.settled, c.quickTries, c.since, got, c.want)
		}
	}
}

// storeIP must apply only for the live connection: a probe finishing after a
// reconnect (conn superseded) must not clobber the new connection's state.
func TestStoreIPGatesOnConnIdentity(t *testing.T) {
	d := newProbeTestDaemon(t) // d.conn is the live connection
	superseded := vpn.NewConnection(nil, nil)

	called := false
	d.storeIP(superseded, func() { called = true })
	if called {
		t.Error("storeIP wrote for a superseded connection")
	}

	d.storeIP(d.conn, func() { called = true })
	if !called {
		t.Error("storeIP did not write for the live connection")
	}
}

// probeIPsLoop must drop pooled idle API connections at the start of a connected
// episode, before the first probe, so the tunnel-mode probe dials fresh through
// the tunnel instead of reusing the physical-NIC connection the pre-connect
// capture left in the pool (which leaves the VPN-IP row stuck at "—"). The
// refresh must come before the probe, not after.
func TestProbeIPsLoopRefreshesConnsOnConnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu     sync.Mutex
		events []string
	)
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	d := &Daemon{
		ctx:          ctx,
		conn:         vpn.NewConnection(nil, nil),
		stateOf:      func(*vpn.Connection) vpn.State { return vpn.StateConnected },
		refreshConns: func() { record("refresh") },
		locate: func(context.Context) (string, error) {
			record("probe")
			return "185.159.157.1", nil
		},
	}

	done := make(chan struct{})
	go func() { d.probeIPsLoop(d.conn); close(done) }()

	// Wait for the first probe to settle the VPN IP, then stop the loop.
	deadline := time.After(2 * time.Second)
	for {
		d.mu.RLock()
		got := d.vpnIP
		d.mu.RUnlock()
		if got == "185.159.157.1" {
			break
		}
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("probe loop did not settle VPN IP; events=%v", events)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(events) < 2 || events[0] != "refresh" || events[1] != "probe" {
		t.Fatalf("expected a pool refresh immediately before the first probe, got events=%v", events)
	}
}

// refreshAPIConns must be a no-op (not a panic) with no seam and no client — the
// production path exercised by probe unit tests, where d.client is nil.
func TestRefreshAPIConnsNilClientSafe(t *testing.T) {
	(&Daemon{}).refreshAPIConns()
}

func newProbeTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	// probeIPsOnce takes the mode explicitly, so the conn only needs to be a
	// non-nil pointer for storeIP's `d.conn == conn` gating; locate/locateVia
	// are stubbed so it is never dereferenced for the network. stateOf reports
	// Connected so the tunnel-mode store gate passes (a real Connection can't be
	// driven to StateConnected without a live Connect()).
	return &Daemon{
		ctx:     context.Background(),
		conn:    vpn.NewConnection(nil, nil),
		stateOf: func(*vpn.Connection) vpn.State { return vpn.StateConnected },
	}
}
