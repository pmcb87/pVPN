package daemon

import (
	"context"
	"testing"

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
}

// Pre-connect capture records the real IP and marks it pre-connect.
func TestCaptureYourIPPreConnect(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil }
	d.captureYourIPPreConnect()
	if d.yourIP != "72.14.201.205" || !d.yourIPPreConnect {
		t.Errorf("pre-connect capture = %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// A failing capture leaves yourIP empty.
func TestCaptureYourIPPreConnectFailureLeavesEmpty(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.locate = func(ctx context.Context) (string, error) { return "", context.DeadlineExceeded }
	d.captureYourIPPreConnect()
	if d.yourIP != "" || d.yourIPPreConnect {
		t.Errorf("expected empty, got %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// Capture must not clobber an already-set (live) yourIP.
func TestCaptureYourIPPreConnectDoesNotClobber(t *testing.T) {
	d := &Daemon{ctx: context.Background()}
	d.yourIP = "live.value"
	d.locate = func(ctx context.Context) (string, error) { return "stale.value", nil }
	d.captureYourIPPreConnect()
	if d.yourIP != "live.value" || d.yourIPPreConnect {
		t.Errorf("clobbered live value: %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
}

// Proxy mode: yourIP from the direct probe (clears pre-connect), vpnIP from the
// via-netstack probe; ipProbing cleared after the first probe.
func TestProbeIPsOnceProxyMode(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.yourIP, d.yourIPPreConnect, d.ipProbing = "pre.connect.ip", true, true
	d.locate = func(ctx context.Context) (string, error) { return "72.14.201.205", nil }
	d.locateVia = func(ctx context.Context, _ *vpn.Connection) (string, error) { return "185.98.169.79", nil }

	d.probeIPsOnce(d.conn, "proxy", true)

	if d.yourIP != "72.14.201.205" || d.yourIPPreConnect {
		t.Errorf("proxy yourIP = %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
	}
	if d.vpnIP != "185.98.169.79" {
		t.Errorf("proxy vpnIP = %q", d.vpnIP)
	}
	if d.ipProbing {
		t.Errorf("ipProbing should be cleared after first probe")
	}
}

// Tunnel mode: vpnIP from the direct (tunneled) probe; yourIP keeps the
// pre-connect capture; via-netstack probe is NOT called.
func TestProbeIPsOnceTunnelMode(t *testing.T) {
	d := newProbeTestDaemon(t)
	d.yourIP, d.yourIPPreConnect, d.ipProbing = "pre.connect.ip", true, true
	d.locate = func(ctx context.Context) (string, error) { return "185.98.169.79", nil }
	d.locateVia = func(ctx context.Context, _ *vpn.Connection) (string, error) {
		t.Fatal("locateVia must not be called in tunnel mode")
		return "", nil
	}

	d.probeIPsOnce(d.conn, "tunnel", true)

	if d.vpnIP != "185.98.169.79" {
		t.Errorf("tunnel vpnIP = %q", d.vpnIP)
	}
	if d.yourIP != "pre.connect.ip" || !d.yourIPPreConnect {
		t.Errorf("tunnel yourIP changed: %q preConnect=%v", d.yourIP, d.yourIPPreConnect)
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
	d.probeIPsOnce(d.conn, "tunnel", true)
	if d.vpnIP != "" {
		t.Errorf("after fail vpnIP = %q, want empty", d.vpnIP)
	}
	d.probeIPsOnce(d.conn, "tunnel", false)
	if d.vpnIP != "185.98.169.79" {
		t.Errorf("after heal vpnIP = %q", d.vpnIP)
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

func newProbeTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	// probeIPsOnce takes the mode explicitly, so the conn only needs to be a
	// non-nil pointer for storeIP's `d.conn == conn` gating; locate/locateVia
	// are stubbed so it is never dereferenced for the network.
	return &Daemon{ctx: context.Background(), conn: vpn.NewConnection(nil, nil)}
}
