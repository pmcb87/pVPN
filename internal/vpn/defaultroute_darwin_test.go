//go:build darwin

package vpn

import (
	"context"
	"testing"
	"time"
)

func TestWaitForDefaultRoute_CancelledContext(t *testing.T) {
	if hasDefaultRoute() {
		t.Skip("host has a default route; fast path returns true before ctx is consulted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	if WaitForDefaultRoute(ctx, 5*time.Second) {
		t.Fatal("WaitForDefaultRoute returned true with no default route and a cancelled context")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("WaitForDefaultRoute took %v with a cancelled context, want prompt return", d)
	}
}

func TestDefaultRoute_FastPathConsistent(t *testing.T) {
	got := hasDefaultRoute()
	t.Logf("hasDefaultRoute() = %v", got)
	if !got {
		t.Log("no default route observed (sandbox?); skipping fast-path assertion")
		return
	}
	start := time.Now()
	if !WaitForDefaultRoute(context.Background(), 2*time.Second) {
		t.Fatal("hasDefaultRoute() is true but WaitForDefaultRoute returned false")
	}
	if d := time.Since(start); d > 400*time.Millisecond {
		t.Fatalf("fast path took %v, want well under the 500ms poll interval", d)
	}
}
