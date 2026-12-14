package proxy

import (
	"net"
	"strings"
	"testing"
	"time"
)

func dialServer(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, testTimeout)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestServerEndToEnd(t *testing.T) {
	fd := newFakeDialer()
	s, err := New(Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "127.0.0.1:0"}, provide(fd), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	socksAddr, httpAddr := s.Addrs()
	if socksAddr == "" || httpAddr == "" {
		t.Fatalf("Addrs = %q, %q", socksAddr, httpAddr)
	}

	// SOCKS5 CONNECT to 10.1.2.3:80, then echo.
	sc := dialServer(t, socksAddr)
	mustWrite(t, sc, greetNoAuth)
	if got := mustRead(t, sc, 2); string(got) != string(okNoAuth) {
		t.Fatalf("greeting reply = %v", got)
	}
	mustWrite(t, sc, request(0x01, 0x01, []byte{10, 1, 2, 3}, 80))
	if got := mustRead(t, sc, 10); got[0] != 0x05 || got[1] != 0x00 {
		t.Fatalf("connect reply = %v", got)
	}
	mustWrite(t, sc, []byte("socks"))
	if got := string(mustRead(t, sc, 5)); got != "socks" {
		t.Fatalf("socks echo = %q", got)
	}

	// HTTP CONNECT, then echo.
	hc := dialServer(t, httpAddr)
	mustWrite(t, hc, []byte("CONNECT host.test:443 HTTP/1.1\r\nHost: host.test:443\r\n\r\n"))
	const want = "HTTP/1.1 200 Connection established\r\n\r\n"
	if got := string(mustRead(t, hc, len(want))); got != want {
		t.Fatalf("http reply = %q, want %q", got, want)
	}
	mustWrite(t, hc, []byte("http!"))
	if got := string(mustRead(t, hc, 5)); got != "http!" {
		t.Fatalf("http echo = %q", got)
	}

	dialed := fd.dialedAddrs()
	if len(dialed) != 2 || dialed[0] != "tcp|10.1.2.3:80" || dialed[1] != "tcp|host.test:443" {
		t.Fatalf("dialed = %v", dialed)
	}
}

func TestServerHTTPDisabled(t *testing.T) {
	s, err := New(Config{SOCKS5Listen: "127.0.0.1:0"}, provide(newFakeDialer()), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = s.Close() }()
	socksAddr, httpAddr := s.Addrs()
	if socksAddr == "" || httpAddr != "" {
		t.Fatalf("Addrs = %q, %q", socksAddr, httpAddr)
	}
}

func TestServerLocalhostHostname(t *testing.T) {
	s, err := New(Config{SOCKS5Listen: "localhost:0"}, provide(newFakeDialer()), nil)
	if err != nil {
		t.Fatalf("New(localhost): %v", err)
	}
	_ = s.Close()
}

func TestServerConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{"socks5 required", Config{}, "proxy.socks5_listen is required"},
		{"socks5 wildcard", Config{SOCKS5Listen: "0.0.0.0:0"}, "proxy.socks5_listen"},
		{"socks5 empty host", Config{SOCKS5Listen: ":0"}, "proxy.socks5_listen"},
		{"socks5 no port", Config{SOCKS5Listen: "127.0.0.1"}, "proxy.socks5_listen"},
		{"socks5 public ip", Config{SOCKS5Listen: "192.0.2.1:0"}, "proxy.socks5_listen"},
		{"socks5 unresolvable host", Config{SOCKS5Listen: "nonexistent.invalid:0"}, "proxy.socks5_listen"},
		{"http wildcard", Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "0.0.0.0:0"}, "proxy.http_listen"},
		{"http ipv6 wildcard", Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "[::]:0"}, "proxy.http_listen"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := New(tt.cfg, provide(newFakeDialer()), nil)
			if err == nil {
				_ = s.Close()
				t.Fatal("New succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestServerAddressInUse(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()

	_, err = New(Config{SOCKS5Listen: taken.Addr().String()}, provide(newFakeDialer()), nil)
	if err == nil {
		t.Fatal("New succeeded on an address in use")
	}
	if !strings.Contains(err.Error(), "already in use") || !strings.Contains(err.Error(), "proxy.socks5_listen") {
		t.Fatalf("error = %q", err)
	}
}

func TestServerSecondBindFailureReleasesFirst(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()

	// Find a free port for the SOCKS5 listener, then make the HTTP bind fail.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	socksAddr := probe.Addr().String()
	_ = probe.Close()

	_, err = New(Config{SOCKS5Listen: socksAddr, HTTPListen: taken.Addr().String()}, provide(newFakeDialer()), nil)
	if err == nil {
		t.Fatal("New succeeded with HTTP address in use")
	}
	if !strings.Contains(err.Error(), "already in use") || !strings.Contains(err.Error(), "proxy.http_listen") {
		t.Fatalf("error = %q", err)
	}
	// The SOCKS5 listener must have been released.
	ln, err := net.Listen("tcp", socksAddr)
	if err != nil {
		t.Fatalf("socks5 port left bound after failed New: %v", err)
	}
	_ = ln.Close()
}

func TestServerCloseReleasesPortsAndIsIdempotent(t *testing.T) {
	s, err := New(Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "127.0.0.1:0"}, provide(newFakeDialer()), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	socksAddr, httpAddr := s.Addrs()

	// An in-flight connection must be torn down by Close.
	c := dialServer(t, socksAddr)
	mustWrite(t, c, greetNoAuth)
	mustRead(t, c, 2)

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(testTimeout))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("in-flight conn still open after Close")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("in-flight conn not torn down: %v", err)
	}

	for _, addr := range []string{socksAddr, httpAddr} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("port %s not released: %v", addr, err)
		}
		_ = ln.Close()
	}
}

// waitActive polls ActiveConns until it equals want or the timeout elapses.
func waitActive(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for s.ActiveConns() != want {
		if time.Now().After(deadline) {
			t.Fatalf("ActiveConns = %d, want %d", s.ActiveConns(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestServerActiveConns(t *testing.T) {
	s, err := New(Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "127.0.0.1:0"}, provide(newFakeDialer()), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	socksAddr, httpAddr := s.Addrs()

	if got := s.ActiveConns(); got != 0 {
		t.Fatalf("ActiveConns before any connection = %d, want 0", got)
	}

	// Idle clients keep their handlers blocked on the first read, so each
	// accepted connection stays in flight until the client closes it.
	const perListener = 3
	var clients []net.Conn
	for i := 0; i < perListener; i++ {
		clients = append(clients, dialServer(t, socksAddr), dialServer(t, httpAddr))
	}
	waitActive(t, s, 2*perListener)

	// Closing the clients ends the handlers; the count must return to zero.
	for _, c := range clients {
		_ = c.Close()
	}
	waitActive(t, s, 0)
}
