package proxy

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// serveHTTP starts ServeHTTPConn on one end of a pipe and returns the client
// end plus a channel carrying the server's return value.
func serveHTTP(t *testing.T, dp DialerProvider) (net.Conn, <-chan error) {
	t.Helper()
	client, server := net.Pipe()
	errc := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { errc <- ServeHTTPConn(ctx, server, dp) }()
	t.Cleanup(func() {
		cancel()
		_ = client.Close()
	})
	return client, errc
}

func nilProvider() Dialer { return nil }

func TestHTTPConnectSuccess(t *testing.T) {
	fd := newFakeDialer()
	client, errc := serveHTTP(t, provide(fd))

	mustWrite(t, client, []byte("CONNECT example.test:8443 HTTP/1.1\r\nHost: example.test:8443\r\n\r\n"))
	const want = "HTTP/1.1 200 Connection established\r\n\r\n"
	if got := string(mustRead(t, client, len(want))); got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	mustWrite(t, client, []byte("hello"))
	if got := string(mustRead(t, client, 5)); got != "hello" {
		t.Fatalf("echo = %q", got)
	}
	if got := fd.dialedAddrs(); len(got) != 1 || got[0] != "tcp|example.test:8443" {
		t.Fatalf("dialed = %v", got)
	}
	_ = client.Close()
	_ = waitReturn(t, errc)
}

func TestHTTPConnectDefaultPortAndPipelinedBytes(t *testing.T) {
	fd := newFakeDialer()
	client, errc := serveHTTP(t, provide(fd))

	// Bytes sent right behind the CONNECT head must still reach the origin.
	mustWrite(t, client, []byte("CONNECT example.test HTTP/1.1\r\nHost: example.test\r\n\r\nearly"))
	const want = "HTTP/1.1 200 Connection established\r\n\r\n"
	if got := string(mustRead(t, client, len(want))); got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	if got := string(mustRead(t, client, 5)); got != "early" {
		t.Fatalf("echo of pipelined bytes = %q", got)
	}
	if got := fd.dialedAddrs(); len(got) != 1 || got[0] != "tcp|example.test:443" {
		t.Fatalf("dialed = %v", got)
	}
	_ = client.Close()
	_ = waitReturn(t, errc)
}

func TestHTTPConnectDialError(t *testing.T) {
	fd := newFakeDialer()
	fd.dialErr = io.ErrClosedPipe
	client, errc := serveHTTP(t, provide(fd))

	mustWrite(t, client, []byte("CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n"))
	expectBadGateway(t, client)
	if err := waitReturn(t, errc); err == nil {
		t.Fatal("expected an error from the handler")
	}
}

func TestHTTPNilProvider(t *testing.T) {
	for name, req := range map[string]string{
		"connect": "CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n",
		"get":     "GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			client, errc := serveHTTP(t, nilProvider)
			mustWrite(t, client, []byte(req))
			expectBadGateway(t, client)
			_ = waitReturn(t, errc)
		})
	}
}

func expectBadGateway(t *testing.T, c net.Conn) {
	t.Helper()
	if got := string(mustRead(t, c, len(badGateway))); got != badGateway {
		t.Fatalf("reply = %q, want %q", got, badGateway)
	}
}

func TestHTTPAbsoluteURIGet(t *testing.T) {
	fd := newFakeDialer()
	type seen struct {
		target, host, ua, keepAlive, proxyConn string
	}
	got := make(chan seen, 2)
	fd.handler = func(o net.Conn) {
		defer func() { _ = o.Close() }()
		req, err := http.ReadRequest(bufio.NewReader(o))
		if err != nil {
			return
		}
		got <- seen{
			target:    req.RequestURI,
			host:      req.Host,
			ua:        req.Header.Get("User-Agent"),
			keepAlive: req.Header.Get("Keep-Alive"),
			proxyConn: req.Header.Get("Proxy-Connection"),
		}
		_, _ = io.WriteString(o, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\nContent-Type: text/plain\r\n\r\nhello")
	}
	client, errc := serveHTTP(t, provide(fd))

	br := bufio.NewReader(client)
	// Two requests on one client connection exercise the keep-alive loop.
	for i := 0; i < 2; i++ {
		mustWrite(t, client, []byte("GET http://example.test/path?q=1 HTTP/1.1\r\n"+
			"Host: example.test\r\nProxy-Connection: keep-alive\r\nKeep-Alive: 5\r\n\r\n"))
		_ = client.SetReadDeadline(time.Now().Add(testTimeout))
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("read response %d: %v", i, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read body %d: %v", i, err)
		}
		if resp.StatusCode != 200 || string(body) != "hello" {
			t.Fatalf("response %d = %d %q", i, resp.StatusCode, body)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "text/plain" {
			t.Fatalf("Content-Type = %q", ct)
		}
		s := <-got
		if s.target != "/path?q=1" {
			t.Fatalf("origin request target = %q, want /path?q=1", s.target)
		}
		if s.host != "example.test" {
			t.Fatalf("origin Host = %q", s.host)
		}
		if s.ua != "" || s.keepAlive != "" || s.proxyConn != "" {
			t.Fatalf("unexpected forwarded headers: %+v", s)
		}
	}
	addrs := fd.dialedAddrs()
	if len(addrs) != 2 || addrs[0] != "tcp|example.test:80" || addrs[1] != "tcp|example.test:80" {
		t.Fatalf("dialed = %v", addrs)
	}
	_ = client.Close()
	_ = waitReturn(t, errc)
}

func TestHTTPGetClientCloseEndsSession(t *testing.T) {
	fd := newFakeDialer()
	fd.handler = func(o net.Conn) {
		defer func() { _ = o.Close() }()
		if _, err := http.ReadRequest(bufio.NewReader(o)); err != nil {
			return
		}
		_, _ = io.WriteString(o, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	}
	client, errc := serveHTTP(t, provide(fd))

	mustWrite(t, client, []byte("GET http://example.test:8080/ HTTP/1.1\r\nHost: example.test:8080\r\nConnection: close\r\n\r\n"))
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	_ = waitReturn(t, errc)
	expectEOF(t, client)
	if got := fd.dialedAddrs(); len(got) != 1 || got[0] != "tcp|example.test:8080" {
		t.Fatalf("dialed = %v", got)
	}
}

func TestHTTPGetOriginErrorGives502(t *testing.T) {
	fd := newFakeDialer()
	fd.handler = func(o net.Conn) { _ = o.Close() } // origin hangs up without replying
	client, errc := serveHTTP(t, provide(fd))

	mustWrite(t, client, []byte("GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\n\r\n"))
	expectBadGateway(t, client)
	_ = waitReturn(t, errc)
}

func TestHTTPExpectContinue(t *testing.T) {
	fd := newFakeDialer()
	type seen struct {
		expect []string
		body   string
	}
	got := make(chan seen, 1)
	fd.handler = func(o net.Conn) {
		defer func() { _ = o.Close() }()
		req, err := http.ReadRequest(bufio.NewReader(o))
		if err != nil {
			return
		}
		b, _ := io.ReadAll(req.Body)
		got <- seen{expect: req.Header.Values("Expect"), body: string(b)}
		_, _ = io.WriteString(o, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	}
	client, errc := serveHTTP(t, provide(fd))

	mustWrite(t, client, []byte("POST http://example.test/up HTTP/1.1\r\nHost: example.test\r\n"+
		"Content-Length: 4\r\nExpect: 100-continue\r\n\r\n"))
	const want = "HTTP/1.1 100 Continue\r\n\r\n"
	if g := string(mustRead(t, client, len(want))); g != want {
		t.Fatalf("interim = %q, want %q", g, want)
	}
	mustWrite(t, client, []byte("ping"))

	_ = client.SetReadDeadline(time.Now().Add(testTimeout))
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	s := <-got
	if s.body != "ping" || len(s.expect) != 0 {
		t.Fatalf("origin saw body=%q expect=%v", s.body, s.expect)
	}
	_ = client.Close()
	_ = waitReturn(t, errc)
}

func TestHTTPSkipsInterimResponses(t *testing.T) {
	fd := newFakeDialer()
	fd.handler = func(o net.Conn) {
		defer func() { _ = o.Close() }()
		if _, err := http.ReadRequest(bufio.NewReader(o)); err != nil {
			return
		}
		_, _ = io.WriteString(o, "HTTP/1.1 103 Early Hints\r\nLink: </a.css>; rel=preload\r\n\r\n"+
			"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nfinal")
	}
	client, errc := serveHTTP(t, provide(fd))

	mustWrite(t, client, []byte("GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\n\r\n"))
	_ = client.SetReadDeadline(time.Now().Add(testTimeout))
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "final" {
		t.Fatalf("response = %d %q, want 200 final (interim must be skipped)", resp.StatusCode, body)
	}
	_ = client.Close()
	_ = waitReturn(t, errc)
}

// timeoutConn fails every Read with a deadline error, like an idle keep-alive
// connection whose read deadline expired.
type timeoutConn struct{ net.Conn }

func (timeoutConn) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

func TestHTTPIdleTimeoutIsCleanClose(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	errc := make(chan error, 1)
	go func() { errc <- ServeHTTPConn(context.Background(), timeoutConn{server}, provide(newFakeDialer())) }()
	if err := waitReturn(t, errc); err != nil {
		t.Fatalf("idle timeout returned %v, want nil", err)
	}
}

// TestHTTPUpgradeRelaysBidirectionally proves a 101 Switching Protocols over a
// plain absolute-URI request (a) forwards the client's Upgrade headers to the
// origin so it can switch, and (b) splices the two connections afterward so the
// upgraded byte stream flows both ways, instead of closing after the handshake.
func TestHTTPUpgradeRelaysBidirectionally(t *testing.T) {
	fd := newFakeDialer()
	originUpgrade := make(chan string, 1)
	fd.handler = func(o net.Conn) {
		defer func() { _ = o.Close() }()
		obr := bufio.NewReader(o)
		req, err := http.ReadRequest(obr)
		if err != nil {
			originUpgrade <- "read-error"
			return
		}
		originUpgrade <- req.Header.Get("Upgrade")
		// Accept the upgrade, then echo whatever the client sends afterward.
		_, _ = io.WriteString(o, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_, _ = io.Copy(o, obr)
	}
	client, errc := serveHTTP(t, provide(fd))

	mustWrite(t, client, []byte("GET http://example.test/ws HTTP/1.1\r\nHost: example.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))

	_ = client.SetReadDeadline(time.Now().Add(testTimeout))
	cbr := bufio.NewReader(client)
	status, err := cbr.ReadString('\n')
	if err != nil {
		t.Fatalf("read 101 status line: %v", err)
	}
	if !strings.Contains(status, "101") {
		t.Fatalf("status line = %q, want 101", status)
	}
	sawUpgrade := false
	for {
		line, err := cbr.ReadString('\n')
		if err != nil {
			t.Fatalf("read 101 header: %v", err)
		}
		if strings.TrimSpace(line) == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "upgrade:") {
			sawUpgrade = true
		}
	}
	if !sawUpgrade {
		t.Fatalf("101 response to client is missing the Upgrade header")
	}
	// The origin must have seen the Upgrade request header (the forward path no
	// longer strips it).
	if u := <-originUpgrade; u != "websocket" {
		t.Fatalf("origin saw Upgrade=%q, want websocket", u)
	}
	// The connection is now a raw bidirectional pipe: send, expect the echo.
	mustWrite(t, client, []byte("ping"))
	got := make([]byte, 4)
	if _, err := io.ReadFull(cbr, got); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(got) != "ping" {
		t.Fatalf("relayed echo = %q, want ping", got)
	}
	_ = client.Close()
	_ = waitReturn(t, errc)
}
