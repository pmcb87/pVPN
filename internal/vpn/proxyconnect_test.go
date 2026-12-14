package vpn

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestWaitProxyReady exercises the testable core of the proxy connected-check
// with fake handshake/probe funcs. Timeouts are kept tiny and deterministic.
func TestWaitProxyReady(t *testing.T) {
	errProbe := errors.New("probe failed")

	tests := []struct {
		name      string
		timeout   time.Duration
		handshake func() (time.Time, error)
		probe     func(context.Context) error
		wantErr   bool
		errSubstr string
	}{
		{
			name:      "succeeds when probe ok and handshake non-zero",
			timeout:   2 * time.Second,
			handshake: func() (time.Time, error) { return time.Now(), nil },
			probe:     func(context.Context) error { return nil },
			wantErr:   false,
		},
		{
			name:      "times out when probe never succeeds",
			timeout:   300 * time.Millisecond,
			handshake: func() (time.Time, error) { return time.Now(), nil },
			probe:     func(context.Context) error { return errProbe },
			wantErr:   true,
			errSubstr: "did not establish",
		},
		{
			name:      "times out when handshake stays zero",
			timeout:   300 * time.Millisecond,
			handshake: func() (time.Time, error) { return time.Time{}, nil },
			probe:     func(context.Context) error { return nil },
			wantErr:   true,
			errSubstr: "did not establish",
		},
		{
			name:      "times out when handshake errors",
			timeout:   300 * time.Millisecond,
			handshake: func() (time.Time, error) { return time.Time{}, errors.New("no device") },
			probe:     func(context.Context) error { return nil },
			wantErr:   true,
			errSubstr: "did not establish",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			err := waitProxyReady(context.Background(), tt.timeout, tt.handshake, tt.probe)
			elapsed := time.Since(start)

			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tt.errSubstr != "" && !strings.Contains(err.Error(), tt.errSubstr) {
					t.Fatalf("error %q does not contain %q", err, tt.errSubstr)
				}
				// Should return at roughly the deadline, not hang.
				if elapsed > tt.timeout+2*time.Second {
					t.Fatalf("timed out too slowly: %s (timeout %s)", elapsed, tt.timeout)
				}
			} else if err != nil {
				t.Fatalf("expected success, got %v", err)
			}
		})
	}
}

// TestWaitProxyReadyEventualSuccess confirms the loop keeps probing across
// ticks: the probe fails on the first couple of attempts (as it would before
// the handshake completes) and then succeeds.
func TestWaitProxyReadyEventualSuccess(t *testing.T) {
	attempts := 0
	probe := func(context.Context) error {
		attempts++
		if attempts < 3 {
			return errors.New("not ready yet")
		}
		return nil
	}
	handshake := func() (time.Time, error) { return time.Now(), nil }

	if err := waitProxyReady(context.Background(), 2*time.Second, handshake, probe); err != nil {
		t.Fatalf("expected eventual success, got %v", err)
	}
	if attempts < 3 {
		t.Fatalf("expected at least 3 probe attempts, got %d", attempts)
	}
}

// TestWaitProxyReadyCtxCancel confirms a cancelled context returns promptly.
func TestWaitProxyReadyCtxCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	err := waitProxyReady(ctx, 10*time.Second,
		func() (time.Time, error) { return time.Time{}, nil },
		func(context.Context) error { return errors.New("probe failed") })
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("ctx cancel not honored promptly: %s", elapsed)
	}
}

// TestConnectionModeAccessors covers the new mode attribute, accessor, and the
// netstack handle helper: Mode/lastMode reflect the set mode, and currentNet
// is nil when no proxy tunnel has been established.
func TestConnectionModeAccessors(t *testing.T) {
	c := &Connection{mode: "proxy", lastMode: "proxy"}

	if got := c.Mode(); got != "proxy" {
		t.Fatalf("Mode() = %q, want %q", got, "proxy")
	}
	if c.lastMode != "proxy" {
		t.Fatalf("lastMode = %q, want %q", c.lastMode, "proxy")
	}
	// No proxy tunnel is set, so the netstack handle is nil.
	if n := c.currentNet(); n != nil {
		t.Fatalf("currentNet() = %v, want nil", n)
	}
}
