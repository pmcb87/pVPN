package vpn

import (
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/proxy"
)

// nilProvider is a proxy.DialerProvider that always reports the tunnel down.
func nilProvider() proxy.Dialer { return nil }

// TestProxyDialerProviderNil confirms the dialer provider returns the nil
// interface while disconnected (no proxyTun), and that its method value
// satisfies proxy.DialerProvider.
func TestProxyDialerProviderNil(t *testing.T) {
	c := &Connection{mode: "proxy"}

	// The method value must be usable as a proxy.DialerProvider.
	var _ proxy.DialerProvider = c.proxyDialerProvider

	// Disconnected: no proxy tunnel, so currentNet() is nil and the provider
	// must return the literal nil interface (not a typed-nil nsDialer).
	if d := c.proxyDialerProvider(); d != nil {
		t.Fatalf("proxyDialerProvider() = %v, want nil interface when disconnected", d)
	}
}

// TestSetProxyConfigAndProxyAddrs covers the config setter, the bound-address
// accessor, and that closeProxyServer unbinds the listeners.
func TestSetProxyConfigAndProxyAddrs(t *testing.T) {
	c := &Connection{mode: "proxy"}

	// Before any server runs, ProxyAddrs reports nothing bound.
	if s, h := c.ProxyAddrs(); s != "" || h != "" {
		t.Fatalf("ProxyAddrs() before server = (%q,%q), want empties", s, h)
	}

	c.SetProxyConfig("127.0.0.1:0", "127.0.0.1:0")
	if c.proxySOCKS5Addr != "127.0.0.1:0" || c.proxyHTTPAddr != "127.0.0.1:0" {
		t.Fatalf("SetProxyConfig stored (%q,%q)", c.proxySOCKS5Addr, c.proxyHTTPAddr)
	}

	// Build a server directly (no tunnel) to exercise Addrs/close. The
	// provider reports the tunnel down, which is fine for binding.
	srv, err := proxy.New(proxy.Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "127.0.0.1:0"}, nilProvider, nil)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}
	c.mu.Lock()
	c.proxy = srv
	c.mu.Unlock()

	socks5, http := c.ProxyAddrs()
	if !strings.HasPrefix(socks5, "127.0.0.1:") || strings.HasSuffix(socks5, ":0") {
		t.Fatalf("SOCKS5 addr = %q, want bound 127.0.0.1:<port>", socks5)
	}
	if !strings.HasPrefix(http, "127.0.0.1:") || strings.HasSuffix(http, ":0") {
		t.Fatalf("HTTP addr = %q, want bound 127.0.0.1:<port>", http)
	}

	// Full teardown unbinds the listeners.
	c.closeProxyServer()
	if s, h := c.ProxyAddrs(); s != "" || h != "" {
		t.Fatalf("ProxyAddrs() after close = (%q,%q), want empties", s, h)
	}
	// The previously-bound SOCKS5 port must no longer accept connections.
	if conn, err := net.DialTimeout("tcp", socks5, 500*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatalf("SOCKS5 listener %q still accepting after close", socks5)
	}
}

// TestCloseProxyServerIdempotent confirms closeProxyServer is safe when no
// server is present (tunnel mode) and when called twice.
func TestCloseProxyServerIdempotent(t *testing.T) {
	c := &Connection{}
	c.closeProxyServer() // nil proxy: must be a no-op

	srv, err := proxy.New(proxy.Config{SOCKS5Listen: "127.0.0.1:0"}, nilProvider, nil)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}
	c.mu.Lock()
	c.proxy = srv
	c.mu.Unlock()

	c.closeProxyServer()
	c.closeProxyServer() // second call must not panic
	if c.proxy != nil {
		t.Fatalf("c.proxy = %v after close, want nil", c.proxy)
	}
}

// TestProxyServerFailsCleanlyWhileTunnelDown proves the listeners stay bound
// and requests fail cleanly during the reconnect window: with a provider that
// reports the tunnel down, a SOCKS5 CONNECT gets a general-failure (0x01)
// reply rather than a dropped connection.
func TestProxyServerFailsCleanlyWhileTunnelDown(t *testing.T) {
	srv, err := proxy.New(proxy.Config{SOCKS5Listen: "127.0.0.1:0"}, nilProvider, nil)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	socks5, _ := srv.Addrs()
	conn, err := net.DialTimeout("tcp", socks5, 3*time.Second)
	if err != nil {
		t.Fatalf("dial SOCKS5 listener: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	// No-auth greeting.
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("write greeting: %v", err)
	}
	greetReply := make([]byte, 2)
	if _, err := io.ReadFull(conn, greetReply); err != nil {
		t.Fatalf("read greeting reply: %v", err)
	}
	if !bytes.Equal(greetReply, []byte{0x05, 0x00}) {
		t.Fatalf("greeting reply = % x, want 05 00", greetReply)
	}

	// CONNECT 1.2.3.4:80.
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00, 0x01, 1, 2, 3, 4, 0, 80}); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	reply := make([]byte, 10)
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatalf("read CONNECT reply: %v", err)
	}
	if reply[1] != 0x01 {
		t.Fatalf("CONNECT reply code = 0x%02x, want 0x01 (general failure)", reply[1])
	}
}
