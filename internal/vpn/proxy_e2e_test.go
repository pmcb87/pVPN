package vpn

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	xproxy "golang.org/x/net/proxy"
	"golang.zx2c4.com/wireguard/conn/bindtest"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/YourDoritos/pvpn/internal/proxy"
)

// This file proves the whole proxy stack carries real traffic end to end over
// a real in-process WireGuard tunnel, with no network, root, or Proton
// account. Two netstack WireGuard devices are joined by conn/bindtest channel
// binds (in-memory, no UDP). The "server" netstack runs fake TCP/UDP echo
// services, a tiny HTTP server, and a DNS responder; the "client" netstack is
// wrapped in the project's nsDialer and fronted by a real internal/proxy
// Server. Real SOCKS5 and HTTP clients then drive traffic through the proxy
// and we assert the bytes round-trip through the tunnel.

const (
	e2eClientAddr = "10.2.0.2" // client netstack address
	e2eServerAddr = "10.2.0.1" // server netstack address (also its DNS)
	e2eMTU        = 1420

	e2eTCPEchoPort = 80
	e2eUDPEchoPort = 9999
	e2eHTTPPort    = 8080
	e2eDNSPort     = 53

	e2eDomain = "echo.test" // resolved tunnel-side to e2eServerAddr
)

// e2eHarness holds the live tunnel + proxy under test.
type e2eHarness struct {
	cdev *device.Device
	cnet *netstack.Net

	socks5Addr string
	httpAddr   string
}

// newE2EHarness builds the two-device bindtest tunnel, the server-side fake
// services, and the proxy.Server in front of the client netstack. It blocks
// until the tunnel has handshaked and DNS resolves through it, so every
// subtest sees a ready tunnel (even when run individually via -run). All
// resources are torn down via t.Cleanup.
func newE2EHarness(t *testing.T) *e2eHarness {
	t.Helper()

	clientIP := netip.MustParseAddr(e2eClientAddr)
	serverIP := netip.MustParseAddr(e2eServerAddr)

	// Two Curve25519 keypairs. hex form matches wireguard-go's UAPI.
	clientPriv, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	serverPriv, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	clientPub := clientPriv.PublicKey()
	serverPub := serverPriv.PublicKey()

	// In-memory binds. bindtest wires binds[0].target4==1 and
	// binds[1].target4==2, and ParseEndpoint("127.0.0.1:N") -> endpoint N.
	// So the client peer (server) endpoint must be a valid send target for
	// binds[0] -> "127.0.0.1:1", and the server peer (client) endpoint a
	// valid target for binds[1] -> "127.0.0.1:2". After the first packet the
	// receive funcs report the v6 targets (3/4) as the source, so both sides
	// roam onto the matching channels; both channel pairs are symmetric, so
	// traffic flows either way. See conn/bindtest/bindtest.go.
	binds := bindtest.NewChannelBinds()

	// Keepalive is configured AFTER both devices are up, and only on the
	// client. wireguard-go's IpcSet sends an immediate handshake initiation
	// when persistent-keepalive transitions on (device/uapi.go SendKeepalive
	// on pkaOn). Setting it on both sides, before both are up, makes both ends
	// initiate at once — a handshake collision whose recovery waits out the 5s
	// rekey timeout, which was intermittently slower than the readiness
	// deadline. One initiator, with both ends already up, handshakes cleanly;
	// the server learns the client endpoint by roaming on the first packet.
	clientCfg := fmt.Sprintf(
		"private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:1\nallowed_ip=0.0.0.0/0\n",
		hex.EncodeToString(clientPriv[:]), hex.EncodeToString(serverPub[:]),
	)
	serverCfg := fmt.Sprintf(
		"private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:2\nallowed_ip=10.2.0.2/32\n",
		hex.EncodeToString(serverPriv[:]), hex.EncodeToString(clientPub[:]),
	)

	// Client netstack: address 10.2.0.2, DNS 10.2.0.1 (reached through the
	// tunnel). IPv4-only, so LookupContextHost issues only A queries.
	ctun, cnet, err := netstack.CreateNetTUN([]netip.Addr{clientIP}, []netip.Addr{serverIP}, e2eMTU)
	if err != nil {
		t.Fatalf("create client netstack: %v", err)
	}
	cdev := device.NewDevice(ctun, binds[0], device.NewLogger(device.LogLevelError, "wg-client: "))
	if err := cdev.IpcSet(clientCfg); err != nil {
		cdev.Close()
		t.Fatalf("configure client device: %v", err)
	}
	if err := cdev.Up(); err != nil {
		cdev.Close()
		t.Fatalf("bring up client device: %v", err)
	}

	// Server netstack: address 10.2.0.1, no DNS of its own.
	stun, snet, err := netstack.CreateNetTUN([]netip.Addr{serverIP}, nil, e2eMTU)
	if err != nil {
		cdev.Close()
		t.Fatalf("create server netstack: %v", err)
	}
	sdev := device.NewDevice(stun, binds[1], device.NewLogger(device.LogLevelError, "wg-server: "))
	if err := sdev.IpcSet(serverCfg); err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("configure server device: %v", err)
	}
	if err := sdev.Up(); err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("bring up server device: %v", err)
	}

	// Both ends are up: turn on keepalive for the client peer (server), which
	// fires a single clean handshake initiation client -> server.
	if err := cdev.IpcSet(fmt.Sprintf("public_key=%s\npersistent_keepalive_interval=1\n", hex.EncodeToString(serverPub[:]))); err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("enable client keepalive: %v", err)
	}

	// Server-side fake services, all listening on the server netstack.
	tcpLn, err := snet.ListenTCPAddrPort(netip.AddrPortFrom(serverIP, e2eTCPEchoPort))
	if err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("listen tcp echo: %v", err)
	}
	go serveTCPEcho(tcpLn)

	udpEcho, err := snet.ListenUDPAddrPort(netip.AddrPortFrom(serverIP, e2eUDPEchoPort))
	if err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("listen udp echo: %v", err)
	}
	go serveUDPEcho(udpEcho)

	dnsConn, err := snet.ListenUDPAddrPort(netip.AddrPortFrom(serverIP, e2eDNSPort))
	if err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("listen dns: %v", err)
	}
	go serveDNS(dnsConn, serverIP)

	httpLn, err := snet.ListenTCPAddrPort(netip.AddrPortFrom(serverIP, e2eHTTPPort))
	if err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("listen http: %v", err)
	}
	httpSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}),
	}
	go func() { _ = httpSrv.Serve(httpLn) }()

	// The proxy under test, dialing through the client netstack via the real
	// production nsDialer (bound to the tunnel's own IPv4 address).
	dp := func() proxy.Dialer { return nsDialer{n: cnet, localV4: clientIP} }
	srv, err := proxy.New(proxy.Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "127.0.0.1:0"}, dp, nil)
	if err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("proxy.New: %v", err)
	}
	socks5Addr, httpAddr := srv.Addrs()

	t.Cleanup(func() {
		// Stop all traffic sources first: the proxy (Close waits for its
		// handler goroutines, which close both the client- and server-side
		// conns), the HTTP server, and the server-side listeners/packet conns.
		_ = srv.Close()
		_ = httpSrv.Close()
		_ = tcpLn.Close()
		_ = udpEcho.Close()
		_ = dnsConn.Close()

		// Closing those conns only *initiates* TCP teardown; gVisor finishes
		// the FIN/ACK exchange asynchronously on its own goroutines. The pinned
		// netstack's netTun.Close (RemoveNIC + close(incomingPacket)) is not
		// synchronized against a concurrent WriteNotify from such a goroutine,
		// so closing a device while its stack still has in-flight packets is a
		// data race (tun/netstack/tun.go). There is no exported stack.Wait.
		//
		// First stop WireGuard's persistent keepalive (interval=1 keeps bytes
		// moving every second, so the tunnels never look idle), then wait for
		// both devices' byte counters to go quiet instead of sleeping a fixed
		// interval. A blind sleep is a timing gamble a slow or heavily-parallel
		// CI runner loses; polling until genuinely idle drains gVisor's pending
		// writes first, making the close race-free regardless of scheduling.
		_ = cdev.IpcSet(fmt.Sprintf(
			"public_key=%s\npersistent_keepalive_interval=0\n",
			hex.EncodeToString(serverPub[:]),
		))
		waitDevicesQuiescent(t, cdev, sdev)
		closeDeviceWithTimeout(t, cdev)
		closeDeviceWithTimeout(t, sdev)
	})

	h := &e2eHarness{cdev: cdev, cnet: cnet, socks5Addr: socks5Addr, httpAddr: httpAddr}

	// Drive and confirm the handshake + tunnel-side DNS before any subtest.
	h.waitReady(t)
	return h
}

// waitReady blocks until the WireGuard handshake has completed AND a DNS
// lookup resolves through the tunnel. It is the exact connected-check core the
// daemon uses (waitProxyReady), with a real handshake reader and DNS probe.
func (h *e2eHarness) waitReady(t *testing.T) {
	t.Helper()
	err := waitProxyReady(context.Background(), 15*time.Second,
		func() (time.Time, error) { return lastHandshakeTime(h.cdev) },
		func(pctx context.Context) error {
			_, e := h.cnet.LookupContextHost(pctx, e2eDomain)
			return e
		})
	if err != nil {
		t.Fatalf("tunnel did not become ready: %v", err)
	}
}

// lastHandshakeTime reads last_handshake_time_sec from the device UAPI, the
// same field netstackTunnel.Stats parses.
func lastHandshakeTime(dev *device.Device) (time.Time, error) {
	var buf strings.Builder
	if err := dev.IpcGetOperation(&buf); err != nil {
		return time.Time{}, err
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || k != "last_handshake_time_sec" {
			continue
		}
		var sec int64
		_, _ = fmt.Sscanf(v, "%d", &sec)
		if sec > 0 {
			return time.Unix(sec, 0), nil
		}
		return time.Time{}, nil
	}
	return time.Time{}, nil
}

// closeDeviceWithTimeout closes dev, failing the test if Close hangs rather
// than letting the test process wedge.
func closeDeviceWithTimeout(t *testing.T, dev *device.Device) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		dev.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Errorf("device.Close hung")
	}
}

// deviceTransferred sums every rx_bytes and tx_bytes the device's UAPI reports
// across all peers. It is a liveness proxy for the netstack behind the device:
// while gVisor still has packets to push out (the WriteNotify path that races
// netTun.Close), the device's tun reader keeps draining them and tx_bytes keeps
// climbing, so a change between reads means the stack is not yet idle.
func deviceTransferred(dev *device.Device) (int64, error) {
	var buf strings.Builder
	if err := dev.IpcGetOperation(&buf); err != nil {
		return 0, err
	}
	var total int64
	for _, line := range strings.Split(buf.String(), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || (k != "rx_bytes" && k != "tx_bytes") {
			continue
		}
		var n int64
		_, _ = fmt.Sscanf(v, "%d", &n)
		total += n
	}
	return total, nil
}

// waitDevicesQuiescent blocks until none of the devices has transferred any
// bytes for a short stable window, or until a cap elapses. With keepalive off
// and every connection closed, a quiet window means gVisor has finished its
// asynchronous FIN/ACK exchanges and has no pending WriteNotify, so closing the
// netstack devices will not race the unsynchronized close(incomingPacket) in
// the pinned netstack. This replaces a fixed settle sleep, which gambles on
// timing; polling until genuinely idle holds regardless of CI scheduling.
func waitDevicesQuiescent(t *testing.T, devs ...*device.Device) {
	t.Helper()
	const (
		pollInterval = 20 * time.Millisecond
		stableNeeded = 5 // consecutive unchanged polls (~100ms with no traffic)
		maxWait      = 5 * time.Second
	)
	last := make([]int64, len(devs))
	for i, d := range devs {
		last[i], _ = deviceTransferred(d)
	}
	stable := 0
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		time.Sleep(pollInterval)
		changed := false
		for i, d := range devs {
			cur, err := deviceTransferred(d)
			if err != nil {
				return // device already going away; nothing left to drain
			}
			if cur != last[i] {
				changed = true
			}
			last[i] = cur
		}
		if changed {
			stable = 0
			continue
		}
		if stable++; stable >= stableNeeded {
			return
		}
	}
	t.Logf("waitDevicesQuiescent: tunnels still not idle after %s; closing anyway", maxWait)
}

// serveTCPEcho accepts connections and echoes bytes until the listener closes.
func serveTCPEcho(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			_, _ = io.Copy(c, c)
		}(conn)
	}
}

// serveUDPEcho echoes every datagram back to its sender until pc closes.
func serveUDPEcho(pc net.PacketConn) {
	buf := make([]byte, 64*1024)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		_, _ = pc.WriteTo(buf[:n], from)
	}
}

// serveDNS answers A queries with answer (and NODATA-success for other types)
// until pc closes. The response format is exactly what the netstack resolver
// (tun/netstack) accepts: Response set, same ID, echoed question, one A answer.
func serveDNS(pc net.PacketConn, answer netip.Addr) {
	buf := make([]byte, 1500)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		resp, err := buildDNSResponse(buf[:n], answer)
		if err != nil {
			continue
		}
		_, _ = pc.WriteTo(resp, from)
	}
}

func buildDNSResponse(query []byte, answer netip.Addr) ([]byte, error) {
	var p dnsmessage.Parser
	hdr, err := p.Start(query)
	if err != nil {
		return nil, err
	}
	q, err := p.Question()
	if err != nil {
		return nil, err
	}
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), dnsmessage.Header{
		ID:                 hdr.ID,
		Response:           true,
		Authoritative:      true,
		RecursionDesired:   hdr.RecursionDesired,
		RecursionAvailable: true,
	})
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(q); err != nil {
		return nil, err
	}
	if q.Type == dnsmessage.TypeA {
		if err := b.StartAnswers(); err != nil {
			return nil, err
		}
		rh := dnsmessage.ResourceHeader{
			Name:  q.Name,
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
			TTL:   60,
		}
		if err := b.AResource(rh, dnsmessage.AResource{A: answer.As4()}); err != nil {
			return nil, err
		}
	}
	return b.Finish()
}

// TestProxyEndToEndOverBindtestTunnel is the hermetic end-to-end test. The
// expensive harness (two WireGuard devices + fake services + proxy) is built
// once and shared across the tunnel-backed subtests.
func TestProxyEndToEndOverBindtestTunnel(t *testing.T) {
	h := newE2EHarness(t)

	// 1. Connected-check: handshake complete + DNS resolves through the
	//    tunnel. newE2EHarness already blocked on this; re-assert explicitly.
	t.Run("ConnectedCheck", func(t *testing.T) {
		h.waitReady(t)
		hs, err := lastHandshakeTime(h.cdev)
		if err != nil {
			t.Fatalf("read handshake: %v", err)
		}
		if hs.IsZero() {
			t.Fatal("handshake time is zero after waitReady")
		}
	})

	// 2. SOCKS5 CONNECT to an IP, via a real x/net/proxy SOCKS5 client.
	t.Run("SOCKS5ConnectIP", func(t *testing.T) {
		d, err := xproxy.SOCKS5("tcp", h.socks5Addr, nil, xproxy.Direct)
		if err != nil {
			t.Fatalf("socks5 client: %v", err)
		}
		conn, err := d.Dial("tcp", net.JoinHostPort(e2eServerAddr, fmt.Sprint(e2eTCPEchoPort)))
		if err != nil {
			t.Fatalf("socks5 dial ip: %v", err)
		}
		assertEcho(t, conn, []byte("hello-over-ip"))
	})

	// 3. SOCKS5 CONNECT to a domain, resolved tunnel-side by the DNS responder.
	t.Run("SOCKS5ConnectDomain", func(t *testing.T) {
		d, err := xproxy.SOCKS5("tcp", h.socks5Addr, nil, xproxy.Direct)
		if err != nil {
			t.Fatalf("socks5 client: %v", err)
		}
		conn, err := d.Dial("tcp", net.JoinHostPort(e2eDomain, fmt.Sprint(e2eTCPEchoPort)))
		if err != nil {
			t.Fatalf("socks5 dial domain: %v", err)
		}
		assertEcho(t, conn, []byte("hello-over-domain"))
	})

	// 4. SOCKS5 UDP ASSOCIATE (hand-rolled per RFC 1928; x/net/proxy has no
	//    UDP support) to the tunnel-side UDP echo, through the shared proxy
	//    backed by the real nsDialer. This drives the proxy's real UDP relay
	//    (handleUDPAssociate + up/downstream) and proves datagrams round-trip
	//    through the WireGuard tunnel. It is the regression guard for the
	//    nsDialer.DialUDP source-binding bug (binding to 0.0.0.0 made every
	//    unconnected WriteTo fail with "no route to host" on gVisor's netstack).
	t.Run("SOCKS5UDPAssociate", func(t *testing.T) {
		testUDPAssociate(t, h.socks5Addr)
	})

	// 5. HTTP proxy forwarding (absolute-URI GET) to a tunnel-side HTTP server,
	//    with the hostname resolved tunnel-side.
	t.Run("HTTPForward", func(t *testing.T) {
		proxyURL, err := url.Parse("http://" + h.httpAddr)
		if err != nil {
			t.Fatalf("parse proxy url: %v", err)
		}
		tr := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr, Timeout: 10 * time.Second}

		resp, err := client.Get(fmt.Sprintf("http://%s:%d/", e2eDomain, e2eHTTPPort))
		if err != nil {
			t.Fatalf("http get through proxy: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if string(body) != "ok" {
			t.Fatalf("body = %q, want %q", body, "ok")
		}
	})
}

// TestProxyEndToEndTunnelDown proves the tunnel-down failure path end to end
// through real clients: a proxy whose DialerProvider reports the tunnel down
// returns SOCKS5 0x01 and HTTP 502. It needs no tunnel, so it builds its own
// proxy server (nilProvider is defined in proxyserver_test.go).
func TestProxyEndToEndTunnelDown(t *testing.T) {
	srv, err := proxy.New(proxy.Config{SOCKS5Listen: "127.0.0.1:0", HTTPListen: "127.0.0.1:0"}, nilProvider, nil)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	socks5Addr, httpAddr := srv.Addrs()

	t.Run("SOCKS5GeneralFailure", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", socks5Addr, 3*time.Second)
		if err != nil {
			t.Fatalf("dial socks5: %v", err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
			t.Fatalf("write greeting: %v", err)
		}
		greet := make([]byte, 2)
		if _, err := io.ReadFull(conn, greet); err != nil {
			t.Fatalf("read greeting reply: %v", err)
		}
		if !bytes.Equal(greet, []byte{0x05, 0x00}) {
			t.Fatalf("greeting reply = % x, want 05 00", greet)
		}
		// CONNECT 10.2.0.1:80.
		if _, err := conn.Write([]byte{0x05, 0x01, 0x00, 0x01, 10, 2, 0, 1, 0, byte(e2eTCPEchoPort)}); err != nil {
			t.Fatalf("write CONNECT: %v", err)
		}
		reply := make([]byte, 10)
		if _, err := io.ReadFull(conn, reply); err != nil {
			t.Fatalf("read CONNECT reply: %v", err)
		}
		if reply[1] != 0x01 {
			t.Fatalf("CONNECT reply code = 0x%02x, want 0x01 (general failure)", reply[1])
		}
	})

	t.Run("HTTPBadGateway", func(t *testing.T) {
		proxyURL, err := url.Parse("http://" + httpAddr)
		if err != nil {
			t.Fatalf("parse proxy url: %v", err)
		}
		tr := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr, Timeout: 5 * time.Second}

		resp, err := client.Get("http://10.2.0.1:80/")
		if err != nil {
			t.Fatalf("http get through down proxy: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
	})
}

// assertEcho writes payload to conn and asserts the same bytes come back.
func assertEcho(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo mismatch: got %q want %q", got, payload)
	}
}

// testUDPAssociate performs a full SOCKS5 UDP ASSOCIATE handshake and relays a
// datagram to the tunnel-side UDP echo, asserting the echo returns.
func testUDPAssociate(t *testing.T, socks5Addr string) {
	t.Helper()
	// Control connection — the association lives as long as it stays open.
	ctrl, err := net.DialTimeout("tcp", socks5Addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial socks5 control: %v", err)
	}
	defer func() { _ = ctrl.Close() }()
	_ = ctrl.SetDeadline(time.Now().Add(10 * time.Second))

	if _, err := ctrl.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("write greeting: %v", err)
	}
	greet := make([]byte, 2)
	if _, err := io.ReadFull(ctrl, greet); err != nil {
		t.Fatalf("read greeting reply: %v", err)
	}
	if !bytes.Equal(greet, []byte{0x05, 0x00}) {
		t.Fatalf("greeting reply = % x, want 05 00", greet)
	}

	// UDP ASSOCIATE request with a 0.0.0.0:0 client address (standard).
	if _, err := ctrl.Write([]byte{0x05, 0x03, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatalf("write ASSOCIATE: %v", err)
	}
	reply := make([]byte, 10)
	if _, err := io.ReadFull(ctrl, reply); err != nil {
		t.Fatalf("read ASSOCIATE reply: %v", err)
	}
	if reply[1] != 0x00 {
		t.Fatalf("ASSOCIATE reply code = 0x%02x, want 0x00 (success)", reply[1])
	}
	if reply[3] != 0x01 {
		t.Fatalf("ASSOCIATE reply atyp = 0x%02x, want 0x01 (IPv4)", reply[3])
	}
	relayAddr := &net.UDPAddr{
		IP:   net.IPv4(reply[4], reply[5], reply[6], reply[7]),
		Port: int(reply[8])<<8 | int(reply[9]),
	}

	uc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen local udp: %v", err)
	}
	defer func() { _ = uc.Close() }()
	_ = uc.SetDeadline(time.Now().Add(10 * time.Second))

	payload := []byte("udp-echo-payload")
	// SOCKS UDP request header: RSV(2) FRAG(1) ATYP(1) ADDR(4) PORT(2) DATA.
	dg := []byte{0x00, 0x00, 0x00, 0x01, 10, 2, 0, 1, byte(e2eUDPEchoPort >> 8), byte(e2eUDPEchoPort & 0xff)}
	dg = append(dg, payload...)
	if _, err := uc.WriteToUDP(dg, relayAddr); err != nil {
		t.Fatalf("write udp datagram: %v", err)
	}

	buf := make([]byte, 64*1024)
	n, _, err := uc.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("read udp echo: %v", err)
	}
	// Reply header for an IPv4 source is 10 bytes (RSV 2 + FRAG 1 + ATYP 1 +
	// ADDR 4 + PORT 2); the payload follows.
	if n < 10 {
		t.Fatalf("udp reply too short: %d bytes", n)
	}
	if got := buf[10:n]; !bytes.Equal(got, payload) {
		t.Fatalf("udp echo mismatch: got %q want %q", got, payload)
	}
}
