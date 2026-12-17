package tui

import (
	"testing"

	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/i18n"
)

// TestStandaloneProxyRefused verifies the standalone (no-daemon) connect path
// refuses a proxy-mode config with a clear message, rather than silently
// connecting in tunnel mode against the user's configuration. The guard runs
// before any network or client use, so nil client/server are safe here.
func TestStandaloneProxyRefused(t *testing.T) {
	cfg := &config.Config{}
	cfg.Connection.Mode = "proxy"

	msg := connectToServer(nil, cfg, nil)()

	errMsg, ok := msg.(connectErrorMsg)
	if !ok {
		t.Fatalf("connectToServer returned %T, want connectErrorMsg", msg)
	}
	if errMsg.Err == nil {
		t.Fatal("connectErrorMsg.Err is nil, want a proxy-needs-daemon message")
	}
	if want := i18n.T("status.proxy_needs_daemon"); errMsg.Err.Error() != want {
		t.Fatalf("error = %q, want %q", errMsg.Err.Error(), want)
	}
}
