package daemon

import (
	"context"
	"testing"

	"github.com/YourDoritos/pvpn/internal/ipc"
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
