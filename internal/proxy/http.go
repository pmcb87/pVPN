package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"time"
)

const (
	badGateway = "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
	badRequest = "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"

	// httpIdleTimeout bounds the wait for each request head, which doubles as
	// the keep-alive idle timeout.
	httpIdleTimeout = 90 * time.Second
	// errDrainLimit bounds how much unread request body is discarded before
	// closing after an error response, so the client can read it (no RST).
	errDrainLimit = 4096
)

// hopByHopHeaders are connection-management headers that must not be
// forwarded by a proxy (RFC 9110 section 7.6.1). Transfer-Encoding and
// Content-Length are deliberately not listed: net/http has already consumed
// them while parsing, and Write re-derives the framing.
var hopByHopHeaders = []string{
	"Connection",
	"Proxy-Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer",
	"Upgrade",
}

// ServeHTTPConn serves one HTTP proxy client connection: CONNECT tunnels and
// absolute-URI request forwarding. Every outbound connection is dialed through
// the Dialer returned by dp; the host network is never used. It always closes c.
func ServeHTTPConn(ctx context.Context, c net.Conn, dp DialerProvider) error {
	defer func() { _ = c.Close() }()
	// On cancel (e.g. tunnel reconnect) unblock any pending read on c.
	stopC := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stopC()

	br := bufio.NewReader(c)
	for {
		// Bound the wait for each request head so an idle or slow client
		// can't pin this goroutine.
		_ = c.SetReadDeadline(time.Now().Add(httpIdleTimeout))
		req, err := http.ReadRequest(br)
		if err != nil {
			var ne net.Error
			if errors.Is(err, io.EOF) || (errors.As(err, &ne) && ne.Timeout()) {
				return nil
			}
			return fmt.Errorf("http proxy: read request: %w", err)
		}
		// The head is in; the body (if any) may take longer than the timeout.
		_ = c.SetReadDeadline(time.Time{})

		if req.Method == http.MethodConnect {
			return handleHTTPConnect(ctx, c, br, req, dp)
		}
		keep, err := forwardHTTP(ctx, c, br, req, dp)
		if err != nil || !keep {
			return err
		}
	}
}

func handleHTTPConnect(ctx context.Context, c net.Conn, br *bufio.Reader, req *http.Request, dp DialerProvider) error {
	d := dp()
	if d == nil {
		failWith(c, req, badGateway)
		return errors.New("http proxy: tunnel down")
	}
	target := withDefaultPort(req.Host, "443")
	origin, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		failWith(c, req, badGateway)
		return fmt.Errorf("http proxy: dial %s: %w", target, err)
	}
	defer func() { _ = origin.Close() }()
	// On cancel close the tunnel side too, so the relay ends instead of
	// blocking on origin.Read.
	stop := context.AfterFunc(ctx, func() { _ = origin.Close() })
	defer stop()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return fmt.Errorf("http proxy: write reply: %w", err)
	}
	_ = c.SetReadDeadline(time.Time{})
	client := c
	if br.Buffered() > 0 {
		// The client pipelined bytes (e.g. a TLS ClientHello) behind the
		// CONNECT head; they sit in br and must reach the origin.
		client = &bufferedConn{Conn: c, r: br}
	}
	relay(client, origin)
	return nil
}

// forwardHTTP forwards one absolute-URI request to its origin and writes the
// response back to the client. It reports whether the client connection can
// serve another request. br is c's buffered reader; it is used only to splice
// an upgraded connection (101) without losing bytes the client pipelined behind
// the request head.
func forwardHTTP(ctx context.Context, c net.Conn, br *bufio.Reader, req *http.Request, dp DialerProvider) (bool, error) {
	host := req.URL.Host
	if host == "" {
		host = req.Host
	}
	if host == "" {
		failWith(c, req, badRequest)
		return false, errors.New("http proxy: request has no host")
	}
	d := dp()
	if d == nil {
		failWith(c, req, badGateway)
		return false, errors.New("http proxy: tunnel down")
	}
	target := withDefaultPort(host, "80")
	origin, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		failWith(c, req, badGateway)
		return false, fmt.Errorf("http proxy: dial %s: %w", target, err)
	}
	defer func() { _ = origin.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = origin.Close() })
	defer stop()

	clientClose := req.Close
	if expectsContinue(req.Header) {
		// Terminate the expectation at this hop: tell the client to send its
		// body now, and don't let the origin send a second 100.
		if _, err := io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n"); err != nil {
			return false, fmt.Errorf("http proxy: write 100-continue: %w", err)
		}
		req.Header.Del("Expect")
	}
	// An HTTP Upgrade (e.g. WebSocket) must survive this hop. stripHopByHop
	// drops Connection and the headers it names (including Upgrade), so for an
	// upgrade request capture and re-add them — otherwise the origin never
	// switches protocols and the 101 branch below is unreachable.
	upgrade := isUpgradeRequest(req)
	upgradeHdr := req.Header.Get("Upgrade")
	stripHopByHop(req.Header)
	if upgrade {
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", upgradeHdr)
	}
	if _, ok := req.Header["User-Agent"]; !ok {
		// An empty value stops Request.Write from injecting Go's default UA.
		req.Header["User-Agent"] = []string{""}
	}
	// Request.Write emits origin-form (path only) plus a Host header.
	if err := req.Write(origin); err != nil {
		failWith(c, req, badGateway)
		return false, fmt.Errorf("http proxy: write request to %s: %w", target, err)
	}
	obr := bufio.NewReader(origin)
	var resp *http.Response
	for {
		resp, err = http.ReadResponse(obr, req)
		if err != nil {
			failWith(c, req, badGateway)
			return false, fmt.Errorf("http proxy: read response from %s: %w", target, err)
		}
		// Skip interim 1xx responses (100, 103, ...); only the final one is
		// forwarded. 101 Switching Protocols is forwarded as final.
		if resp.StatusCode < 100 || resp.StatusCode >= 200 || resp.StatusCode == http.StatusSwitchingProtocols {
			break
		}
		_ = resp.Body.Close()
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusSwitchingProtocols {
		// Protocol upgrade accepted: forward the 101 head verbatim (the Upgrade
		// and Connection headers must survive, so no stripHopByHop and no added
		// Close), then splice client and origin so the upgraded byte stream
		// flows both ways — as handleHTTPConnect does for CONNECT.
		if _, err := io.WriteString(c, "HTTP/1.1 "+resp.Status+"\r\n"); err != nil {
			return false, fmt.Errorf("http proxy: write 101 status: %w", err)
		}
		if err := resp.Header.Write(c); err != nil {
			return false, fmt.Errorf("http proxy: write 101 headers: %w", err)
		}
		if _, err := io.WriteString(c, "\r\n"); err != nil {
			return false, fmt.Errorf("http proxy: write 101 head: %w", err)
		}
		client := net.Conn(c)
		if br.Buffered() > 0 {
			client = &bufferedConn{Conn: c, r: br}
		}
		originSide := net.Conn(origin)
		if obr.Buffered() > 0 {
			originSide = &bufferedConn{Conn: origin, r: obr}
		}
		relay(client, originSide)
		return false, nil
	}
	stripHopByHop(resp.Header)
	if clientClose {
		resp.Close = true
	}
	if err := resp.Write(c); err != nil {
		return false, fmt.Errorf("http proxy: write response: %w", err)
	}
	return !clientClose && !resp.Close, nil
}

// expectsContinue reports whether the request carries Expect: 100-continue.
func expectsContinue(h http.Header) bool {
	for _, v := range h.Values("Expect") {
		if strings.EqualFold(strings.TrimSpace(v), "100-continue") {
			return true
		}
	}
	return false
}

// failWith writes a complete error response. It first discards a bounded
// amount of any unread request body (briefly) so closing the socket doesn't
// RST the client before it reads the response. Requests waiting on a 100
// Continue haven't sent a body, so they are not drained.
func failWith(c net.Conn, req *http.Request, resp string) {
	if req.Body != nil && !expectsContinue(req.Header) {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = io.CopyN(io.Discard, req.Body, errDrainLimit)
	}
	_, _ = io.WriteString(c, resp)
}

// isUpgradeRequest reports whether req asks to switch protocols (e.g. a
// WebSocket handshake): a non-empty Upgrade header plus a Connection header
// listing the "upgrade" token.
func isUpgradeRequest(req *http.Request) bool {
	if req.Header.Get("Upgrade") == "" {
		return false
	}
	for _, v := range req.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(textproto.TrimString(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

// stripHopByHop removes hop-by-hop headers, including any header named by the
// Connection header value.
func stripHopByHop(h http.Header) {
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if name = textproto.TrimString(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopByHopHeaders {
		h.Del(name)
	}
}

// withDefaultPort returns hostport with defPort appended when it has no port.
func withDefaultPort(hostport, defPort string) string {
	if _, _, err := net.SplitHostPort(hostport); err == nil {
		return hostport
	}
	return net.JoinHostPort(strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]"), defPort)
}

// bufferedConn reads from r (a bufio.Reader wrapping the embedded Conn) so
// bytes already buffered during request parsing are not lost.
type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// CloseWrite half-closes the underlying conn when supported, else closes it.
func (b *bufferedConn) CloseWrite() error {
	if cw, ok := b.Conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return b.Close()
}
