package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

const testTimeout = 3 * time.Second

// fakeDialer is a Dialer backed by net.Pipe echo servers and an echoing
// PacketConn. It records everything asked of it.
type fakeDialer struct {
	mu       sync.Mutex
	dialed   []string
	dialErr  error
	hosts    map[string][]string
	udp      *fakePacketConn
	udpErr   error
	lookedUp []string
	// handler, when set, serves the origin side of each dialed conn instead
	// of the default echo.
	handler func(net.Conn)
}

func newFakeDialer() *fakeDialer {
	return &fakeDialer{hosts: map[string][]string{"example.test": {"2001:db8::1", "10.9.8.7"}}}
}

func (f *fakeDialer) DialContext(_ context.Context, network, address string) (net.Conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialed = append(f.dialed, network+"|"+address)
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	local, remote := net.Pipe()
	if f.handler != nil {
		go f.handler(remote)
		return local, nil
	}
	go func() {
		_, _ = io.Copy(remote, remote)
		_ = remote.Close()
	}()
	return local, nil
}

func (f *fakeDialer) DialUDP() (net.PacketConn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.udpErr != nil {
		return nil, f.udpErr
	}
	f.udp = newFakePacketConn()
	return f.udp, nil
}

func (f *fakeDialer) LookupHost(_ context.Context, host string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookedUp = append(f.lookedUp, host)
	if ips, ok := f.hosts[host]; ok {
		return ips, nil
	}
	return nil, errors.New("no such host")
}

func (f *fakeDialer) lookups() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.lookedUp...)
}

func (f *fakeDialer) dialedAddrs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dialed...)
}

type fakePacket struct {
	data []byte
	addr net.Addr
}

// fakePacketConn echoes every datagram written to it back from the same
// address. ReadFrom unblocks when the conn is closed.
type fakePacketConn struct {
	in     chan fakePacket
	closed chan struct{}
	once   sync.Once

	mu    sync.Mutex
	dests []string
}

func newFakePacketConn() *fakePacketConn {
	return &fakePacketConn{in: make(chan fakePacket, 16), closed: make(chan struct{})}
}

func (p *fakePacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	select {
	case <-p.closed:
		return 0, net.ErrClosed
	default:
	}
	p.mu.Lock()
	p.dests = append(p.dests, addr.String())
	p.mu.Unlock()
	p.in <- fakePacket{data: append([]byte(nil), b...), addr: addr}
	return len(b), nil
}

func (p *fakePacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case pkt := <-p.in:
		return copy(b, pkt.data), pkt.addr, nil
	case <-p.closed:
		return 0, nil, net.ErrClosed
	}
}

func (p *fakePacketConn) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *fakePacketConn) isClosed() bool {
	select {
	case <-p.closed:
		return true
	default:
		return false
	}
}

func (p *fakePacketConn) destinations() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.dests...)
}

func (p *fakePacketConn) LocalAddr() net.Addr              { return &net.UDPAddr{IP: net.IPv4(10, 0, 0, 2)} }
func (p *fakePacketConn) SetDeadline(time.Time) error      { return nil }
func (p *fakePacketConn) SetReadDeadline(time.Time) error  { return nil }
func (p *fakePacketConn) SetWriteDeadline(time.Time) error { return nil }

func provide(d Dialer) DialerProvider { return func() Dialer { return d } }

// serve starts ServeSOCKS5Conn on one end of a pipe and returns the client end
// plus a channel carrying the server's return value.
func serve(t *testing.T, dp DialerProvider) (net.Conn, <-chan error) {
	t.Helper()
	client, server := net.Pipe()
	errc := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { errc <- ServeSOCKS5Conn(ctx, server, dp) }()
	t.Cleanup(func() {
		cancel()
		_ = client.Close()
	})
	return client, errc
}

func mustWrite(t *testing.T, c net.Conn, b []byte) {
	t.Helper()
	_ = c.SetWriteDeadline(time.Now().Add(testTimeout))
	if _, err := c.Write(b); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func mustRead(t *testing.T, c net.Conn, n int) []byte {
	t.Helper()
	buf := make([]byte, n)
	_ = c.SetReadDeadline(time.Now().Add(testTimeout))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read %d bytes: %v", n, err)
	}
	return buf
}

func expectEOF(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(testTimeout))
	if n, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF, got n=%d err=%v", n, err)
	}
}

func waitReturn(t *testing.T, errc <-chan error) error {
	t.Helper()
	select {
	case err := <-errc:
		return err
	case <-time.After(testTimeout):
		t.Fatal("ServeSOCKS5Conn did not return")
		return nil
	}
}

var (
	greetNoAuth = []byte{0x05, 0x01, 0x00}
	okNoAuth    = []byte{0x05, 0x00}
)

func request(cmd, atyp byte, addr []byte, port uint16) []byte {
	b := []byte{0x05, cmd, 0x00, atyp}
	b = append(b, addr...)
	return append(b, byte(port>>8), byte(port))
}

func domainAddr(name string) []byte { return append([]byte{byte(len(name))}, name...) }

func replyBytes(rep byte) []byte { return []byte{0x05, rep, 0x00, 0x01, 0, 0, 0, 0, 0, 0} }

func TestGreeting(t *testing.T) {
	tests := []struct {
		name    string
		offer   []byte
		want    []byte
		wantErr bool
	}{
		{"no-auth only", []byte{0x05, 0x01, 0x00}, okNoAuth, false},
		{"no-auth among others", []byte{0x05, 0x03, 0x02, 0x00, 0x01}, okNoAuth, false},
		{"no acceptable method", []byte{0x05, 0x01, 0x02}, []byte{0x05, 0xFF}, true},
		{"zero methods", []byte{0x05, 0x00}, []byte{0x05, 0xFF}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, errc := serve(t, provide(newFakeDialer()))
			mustWrite(t, client, tc.offer)
			if got := mustRead(t, client, 2); !bytes.Equal(got, tc.want) {
				t.Fatalf("greeting reply = % x, want % x", got, tc.want)
			}
			if tc.wantErr {
				expectEOF(t, client)
				if err := waitReturn(t, errc); err == nil {
					t.Fatal("expected error from server")
				}
			}
		})
	}
}

func TestBadVersion(t *testing.T) {
	client, errc := serve(t, provide(newFakeDialer()))
	mustWrite(t, client, []byte{0x04, 0x00})
	expectEOF(t, client)
	if err := waitReturn(t, errc); err == nil {
		t.Fatal("expected error for SOCKS4 greeting")
	}
}

func TestRejectedRequests(t *testing.T) {
	failing := newFakeDialer()
	failing.dialErr = errors.New("boom")
	udpFailing := newFakeDialer()
	udpFailing.udpErr = errors.New("no udp")
	tests := []struct {
		name string
		dp   DialerProvider
		req  []byte
		want byte
	}{
		{"connect with nil provider", func() Dialer { return nil },
			request(0x01, 0x01, []byte{1, 2, 3, 4}, 80), 0x01},
		{"connect dial error", provide(failing),
			request(0x01, 0x01, []byte{1, 2, 3, 4}, 80), 0x01},
		{"connect IPv6", provide(newFakeDialer()),
			request(0x01, 0x04, net.ParseIP("2001:db8::1").To16(), 80), 0x08},
		{"unknown atyp", provide(newFakeDialer()),
			[]byte{0x05, 0x01, 0x00, 0x09}, 0x08},
		{"bind", provide(newFakeDialer()),
			request(0x02, 0x01, []byte{0, 0, 0, 0}, 0), 0x07},
		{"unknown command", provide(newFakeDialer()),
			request(0x7f, 0x01, []byte{0, 0, 0, 0}, 0), 0x07},
		{"udp associate with nil provider", func() Dialer { return nil },
			request(0x03, 0x01, []byte{0, 0, 0, 0}, 0), 0x01},
		{"udp associate DialUDP error", provide(udpFailing),
			request(0x03, 0x01, []byte{0, 0, 0, 0}, 0), 0x01},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, errc := serve(t, tc.dp)
			mustWrite(t, client, greetNoAuth)
			mustRead(t, client, 2)
			mustWrite(t, client, tc.req)
			if got, want := mustRead(t, client, 10), replyBytes(tc.want); !bytes.Equal(got, want) {
				t.Fatalf("reply = % x, want % x", got, want)
			}
			expectEOF(t, client)
			waitReturn(t, errc)
		})
	}
}

func TestConnectRelay(t *testing.T) {
	tests := []struct {
		name     string
		req      []byte
		wantDial string
	}{
		{"ipv4", request(0x01, 0x01, []byte{93, 184, 216, 34}, 443), "tcp|93.184.216.34:443"},
		{"domain passed through unresolved", request(0x01, 0x03, domainAddr("example.test"), 8080), "tcp|example.test:8080"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fd := newFakeDialer()
			client, errc := serve(t, provide(fd))
			mustWrite(t, client, greetNoAuth)
			if got := mustRead(t, client, 2); !bytes.Equal(got, okNoAuth) {
				t.Fatalf("greeting reply = % x", got)
			}
			mustWrite(t, client, tc.req)
			if got, want := mustRead(t, client, 10), replyBytes(0x00); !bytes.Equal(got, want) {
				t.Fatalf("reply = % x, want % x", got, want)
			}
			mustWrite(t, client, []byte("ping through tunnel"))
			if got := mustRead(t, client, len("ping through tunnel")); string(got) != "ping through tunnel" {
				t.Fatalf("echo = %q", got)
			}
			if got := fd.dialedAddrs(); len(got) != 1 || got[0] != tc.wantDial {
				t.Fatalf("dialed = %v, want [%s]", got, tc.wantDial)
			}
			if got := fd.lookups(); len(got) != 0 {
				t.Fatalf("proxy resolved locally: %v", got)
			}
			_ = client.Close()
			if err := waitReturn(t, errc); err != nil {
				t.Fatalf("server returned %v", err)
			}
		})
	}
}

// udpDatagram builds a SOCKS5 UDP request datagram.
func udpDatagram(frag, atyp byte, addr []byte, port uint16, payload string) []byte {
	pkt := append([]byte{0, 0, frag, atyp}, addr...)
	pkt = append(pkt, byte(port>>8), byte(port))
	return append(pkt, payload...)
}

// startAssociation performs a UDP ASSOCIATE and returns the control conn, the
// server's return channel, and a UDP socket connected to the relay.
func startAssociation(t *testing.T, fd *fakeDialer) (net.Conn, <-chan error, *net.UDPConn) {
	t.Helper()
	client, errc := serve(t, provide(fd))
	mustWrite(t, client, greetNoAuth)
	mustRead(t, client, 2)
	mustWrite(t, client, request(0x03, 0x01, []byte{0, 0, 0, 0}, 0))
	rep := mustRead(t, client, 10)
	relayAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(rep[8])<<8 | int(rep[9])}
	udp, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, relayAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udp.Close() })
	return client, errc, udp
}

func udpRoundTrip(t *testing.T, udp *net.UDPConn, pkt []byte) []byte {
	t.Helper()
	if _, err := udp.Write(pkt); err != nil {
		t.Fatal(err)
	}
	_ = udp.SetReadDeadline(time.Now().Add(testTimeout))
	buf := make([]byte, 1500)
	n, err := udp.Read(buf)
	if err != nil {
		t.Fatalf("udp read: %v", err)
	}
	return buf[:n]
}

func (f *fakeDialer) tunnel() *fakePacketConn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.udp
}

func TestUDPDroppedDatagrams(t *testing.T) {
	fd := newFakeDialer()
	_, _, udp := startAssociation(t, fd)

	// Pin the client with a valid first datagram.
	udpRoundTrip(t, udp, udpDatagram(0, 0x01, []byte{1, 1, 1, 1}, 1, "pin"))

	// A different source address must be ignored.
	foreign, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, udp.RemoteAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = foreign.Close() }()
	if _, err := foreign.Write(udpDatagram(0, 0x01, []byte{7, 7, 7, 7}, 7, "foreign")); err != nil {
		t.Fatal(err)
	}
	_ = foreign.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, err := foreign.Read(make([]byte, 1500)); err == nil {
		t.Fatalf("foreign source got %d bytes back", n)
	}

	// An IPv6 destination must be dropped.
	if _, err := udp.Write(udpDatagram(0, 0x04, net.ParseIP("2001:db8::1").To16(), 9, "v6")); err != nil {
		t.Fatal(err)
	}

	// The relay handles datagrams in order, so once this echo returns the
	// earlier ones were processed (and dropped).
	got := udpRoundTrip(t, udp, udpDatagram(0, 0x01, []byte{2, 2, 2, 2}, 2, "last"))
	if !bytes.HasSuffix(got, []byte("last")) {
		t.Fatalf("unexpected reply % x", got)
	}
	want := []string{"1.1.1.1:1", "2.2.2.2:2"}
	gotDests := fd.tunnel().destinations()
	if len(gotDests) != len(want) || gotDests[0] != want[0] || gotDests[1] != want[1] {
		t.Fatalf("destinations = %v, want %v", gotDests, want)
	}
}

func TestParseUDPDatagramMalformed(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
	}{
		{"nil", nil},
		{"shorter than header", []byte{0, 0, 0}},
		{"bad RSV", []byte{0, 1, 0, 0x01, 1, 2, 3, 4, 0, 80}},
		{"truncated ipv4", []byte{0, 0, 0, 0x01, 1, 2}},
		{"truncated ipv6", []byte{0, 0, 0, 0x04, 1, 2, 3, 4}},
		{"missing domain length", []byte{0, 0, 0, 0x03}},
		{"truncated domain", []byte{0, 0, 0, 0x03, 10, 'a', 'b'}},
		{"missing port", []byte{0, 0, 0, 0x01, 1, 2, 3, 4}},
		{"one port byte", []byte{0, 0, 0, 0x01, 1, 2, 3, 4, 0}},
		{"unknown atyp", []byte{0, 0, 0, 0x09, 1, 2, 3, 4, 0, 80}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, _, _, err := parseUDPDatagram(tc.in); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	// A well-formed datagram with empty payload still parses.
	if _, _, host, port, data, err := parseUDPDatagram([]byte{0, 0, 0, 0x01, 1, 2, 3, 4, 0, 80}); err != nil || host != "1.2.3.4" || port != 80 || len(data) != 0 {
		t.Fatalf("valid datagram: %q %d %v %v", host, port, data, err)
	}
}

func TestUDPAssociate(t *testing.T) {
	fd := newFakeDialer()
	client, errc := serve(t, provide(fd))
	mustWrite(t, client, greetNoAuth)
	mustRead(t, client, 2)
	mustWrite(t, client, request(0x03, 0x01, []byte{0, 0, 0, 0}, 0))

	rep := mustRead(t, client, 10)
	if !bytes.Equal(rep[:4], []byte{0x05, 0x00, 0x00, 0x01}) || !bytes.Equal(rep[4:8], []byte{127, 0, 0, 1}) {
		t.Fatalf("reply = % x", rep)
	}
	relayAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(rep[8])<<8 | int(rep[9])}
	if relayAddr.Port == 0 {
		t.Fatal("relay port is zero")
	}

	udp, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, relayAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udp.Close() }()

	roundTrip := func(atyp byte, addr []byte, port uint16, payload string) []byte {
		t.Helper()
		pkt := append([]byte{0, 0, 0, atyp}, addr...)
		pkt = append(pkt, byte(port>>8), byte(port))
		pkt = append(pkt, payload...)
		if _, err := udp.Write(pkt); err != nil {
			t.Fatal(err)
		}
		_ = udp.SetReadDeadline(time.Now().Add(testTimeout))
		buf := make([]byte, 1500)
		n, err := udp.Read(buf)
		if err != nil {
			t.Fatalf("udp read: %v", err)
		}
		return buf[:n]
	}

	// IPv4 destination: reply carries the source (the destination) as header.
	got := roundTrip(0x01, []byte{1, 2, 3, 4}, 53, "hello")
	want := append([]byte{0, 0, 0, 0x01, 1, 2, 3, 4, 0, 53}, "hello"...)
	if !bytes.Equal(got, want) {
		t.Fatalf("ipv4 echo = % x, want % x", got, want)
	}

	// Domain destination: resolved tunnel-side, first IPv4 result used.
	got = roundTrip(0x03, domainAddr("example.test"), 5353, "dns?")
	want = append([]byte{0, 0, 0, 0x01, 10, 9, 8, 7, 0x14, 0xE9}, "dns?"...)
	if !bytes.Equal(got, want) {
		t.Fatalf("domain echo = % x, want % x", got, want)
	}

	// Fragmented datagram is dropped: send it, then a valid one, and only the
	// valid one must come back.
	frag := append([]byte{0, 0, 1, 0x01, 5, 6, 7, 8, 0, 9}, "frag"...)
	if _, err := udp.Write(frag); err != nil {
		t.Fatal(err)
	}
	got = roundTrip(0x01, []byte{9, 9, 9, 9}, 7, "after")
	if !bytes.Contains(got, []byte("after")) || bytes.Contains(got, []byte("frag")) {
		t.Fatalf("unexpected datagram after fragment: % x", got)
	}

	wantDests := []string{"1.2.3.4:53", "10.9.8.7:5353", "9.9.9.9:7"}
	fd.mu.Lock()
	tun := fd.udp
	fd.mu.Unlock()
	if gotDests := tun.destinations(); len(gotDests) != len(wantDests) {
		t.Fatalf("destinations = %v, want %v", gotDests, wantDests)
	} else {
		for i := range wantDests {
			if gotDests[i] != wantDests[i] {
				t.Fatalf("destinations = %v, want %v", gotDests, wantDests)
			}
		}
	}

	// Closing the control connection tears the association down.
	_ = client.Close()
	waitReturn(t, errc)
	if !tun.isClosed() {
		t.Fatal("tunnel UDP socket not closed after control connection closed")
	}
}

func TestParseRequest(t *testing.T) {
	tests := []struct {
		name     string
		in       []byte
		cmd      byte
		atyp     byte
		host     string
		port     uint16
		wantErr  bool
		wantAtyp bool // error must be errAtypNotSupported
	}{
		{"ipv4", request(0x01, 0x01, []byte{10, 0, 0, 1}, 1080), 0x01, 0x01, "10.0.0.1", 1080, false, false},
		{"domain", request(0x01, 0x03, domainAddr("a.b"), 443), 0x01, 0x03, "a.b", 443, false, false},
		{"ipv6", request(0x01, 0x04, net.ParseIP("::1").To16(), 22), 0x01, 0x04, "::1", 22, false, false},
		{"bad version", []byte{0x04, 0x01, 0x00, 0x01, 1, 2, 3, 4, 0, 80}, 0, 0, "", 0, true, false},
		{"bad atyp", request(0x01, 0x09, []byte{1, 2, 3, 4}, 80), 0, 0, "", 0, true, true},
		{"truncated", []byte{0x05, 0x01, 0x00, 0x01, 1, 2}, 0, 0, "", 0, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd, atyp, host, port, err := parseRequest(bytes.NewReader(tc.in))
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				if tc.wantAtyp && !errors.Is(err, errAtypNotSupported) {
					t.Fatalf("err = %v, want errAtypNotSupported", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cmd != tc.cmd || atyp != tc.atyp || host != tc.host || port != tc.port {
				t.Fatalf("got %x %x %q %d", cmd, atyp, host, port)
			}
		})
	}
}

func TestEncodeReply(t *testing.T) {
	if got, want := encodeReply(0x00, nil), replyBytes(0x00); !bytes.Equal(got, want) {
		t.Fatalf("nil addr: % x", got)
	}
	got := encodeReply(0x00, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0x1234})
	if want := []byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0x12, 0x34}; !bytes.Equal(got, want) {
		t.Fatalf("udp addr: % x", got)
	}
}
