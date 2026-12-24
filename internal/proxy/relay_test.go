package proxy

import (
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"testing"
	"time"
)

// withTimeout installs a watchdog that panics (with the test name) if the test
// body has not called the returned cancel within d. A lifecycle regression then
// FAILS loudly instead of hanging the suite. Use: defer withTimeout(t, d)().
func withTimeout(t *testing.T, d time.Duration) func() {
	t.Helper()
	timer := time.AfterFunc(d, func() { panic("test timed out: " + t.Name()) })
	return func() { timer.Stop() }
}

// fakeNetListener stands in for the tunnel's netstack. It binds REAL loopback
// sockets (ignoring the requested port) and records the actual address so the
// test can dial into the "tunnel".
type fakeNetListener struct {
	mu      sync.Mutex
	tcpAddr string
	udpAddr string
}

func (f *fakeNetListener) ListenTCP(_ uint16) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.tcpAddr = ln.Addr().String()
	f.mu.Unlock()
	return ln, nil
}

func (f *fakeNetListener) ListenUDP(_ uint16) (net.PacketConn, error) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.udpAddr = pc.LocalAddr().String()
	f.mu.Unlock()
	return pc, nil
}

func (f *fakeNetListener) lastTCPAddr() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tcpAddr
}

func (f *fakeNetListener) lastUDPAddr() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.udpAddr
}

// startEchoApp starts a real loopback listener that, for each connection,
// replies "ack:"+data for every chunk it reads until the peer closes. It stands
// in for the user's local app.
func startEchoApp(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						_, _ = c.Write(append([]byte("ack:"), buf[:n]...))
					}
					if err != nil {
						return
					}
				}
			}(c)
		}
	}()
	return ln.Addr().String()
}

// dialTunnel dials the relay's tunnel-side TCP address and registers cleanup.
func dialTunnel(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, testTimeout)
	if err != nil {
		t.Fatalf("dial tunnel %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestRelay_TCP_RelaysToLoopback(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	echoAddr := startEchoApp(t)
	nl := &fakeNetListener{}
	hd := HostDialerFunc(func(_, _ string) (net.Conn, error) { return net.Dial("tcp", echoAddr) })
	r := NewRelay(nl, hd, nil)
	t.Cleanup(r.Stop)

	if err := r.Retarget(51820); err != nil {
		t.Fatalf("Retarget: %v", err)
	}

	c := dialTunnel(t, nl.lastTCPAddr())
	_ = c.SetDeadline(time.Now().Add(testTimeout))
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := make([]byte, len("ack:hello"))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "ack:hello" {
		t.Fatalf("relayed = %q, want %q", got, "ack:hello")
	}
	if s := r.LocalStatus(); s != StatusRelaying {
		t.Fatalf("LocalStatus = %q, want %q", s, StatusRelaying)
	}
}

func TestRelay_TCP_NoLocalListener_SetsStatus(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	nl := &fakeNetListener{}
	hd := HostDialerFunc(func(_, _ string) (net.Conn, error) {
		return nil, errors.New("connection refused")
	})
	r := NewRelay(nl, hd, nil)
	t.Cleanup(r.Stop)

	if err := r.Retarget(51820); err != nil {
		t.Fatalf("Retarget: %v", err)
	}

	c := dialTunnel(t, nl.lastTCPAddr())
	// The relay dials the (missing) local app, fails, and closes the inbound.
	_ = c.SetReadDeadline(time.Now().Add(testTimeout))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("inbound still open, want closed after failed local dial")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("inbound not closed (timed out): %v", err)
	}
	if s := r.LocalStatus(); s != StatusNoLocalListener {
		t.Fatalf("LocalStatus = %q, want %q", s, StatusNoLocalListener)
	}
}

func TestRelay_Retarget_MovesListeners(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	echoAddr := startEchoApp(t)
	nl := &fakeNetListener{}
	hd := HostDialerFunc(func(_, _ string) (net.Conn, error) { return net.Dial("tcp", echoAddr) })
	r := NewRelay(nl, hd, nil)
	t.Cleanup(r.Stop)

	if err := r.Retarget(1111); err != nil {
		t.Fatalf("Retarget(P1): %v", err)
	}
	p1Addr := nl.lastTCPAddr()

	if err := r.Retarget(2222); err != nil {
		t.Fatalf("Retarget(P2): %v", err)
	}
	p2Addr := nl.lastTCPAddr()
	if p1Addr == p2Addr {
		t.Fatalf("P2 reused P1 addr %q", p2Addr)
	}

	// P1 no longer accepts.
	if c, err := net.DialTimeout("tcp", p1Addr, 500*time.Millisecond); err == nil {
		_ = c.Close()
		t.Fatalf("P1 addr %q still accepts after move", p1Addr)
	}

	// P2 relays.
	c := dialTunnel(t, p2Addr)
	_ = c.SetDeadline(time.Now().Add(testTimeout))
	if _, err := c.Write([]byte("hi")); err != nil {
		t.Fatalf("write P2: %v", err)
	}
	got := make([]byte, len("ack:hi"))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatalf("read P2: %v", err)
	}
	if string(got) != "ack:hi" {
		t.Fatalf("P2 relayed = %q, want %q", got, "ack:hi")
	}
}

func TestRelay_Retarget_Zero_Stops(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	nl := &fakeNetListener{}
	hd := HostDialerFunc(net.Dial)
	r := NewRelay(nl, hd, nil)
	t.Cleanup(r.Stop)

	if err := r.Retarget(51820); err != nil {
		t.Fatalf("Retarget: %v", err)
	}
	addr := nl.lastTCPAddr()

	if err := r.Retarget(0); err != nil {
		t.Fatalf("Retarget(0): %v", err)
	}
	if s := r.LocalStatus(); s != StatusIdle {
		t.Fatalf("LocalStatus = %q, want %q", s, StatusIdle)
	}
	if c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond); err == nil {
		_ = c.Close()
		t.Fatalf("addr %q still accepts after Retarget(0)", addr)
	}
}

func TestRelay_Stop_Idempotent(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	nl := &fakeNetListener{}
	hd := HostDialerFunc(net.Dial)
	r := NewRelay(nl, hd, nil)

	r.Stop()
	r.Stop() // must not panic

	if err := r.Retarget(51820); err != nil {
		t.Fatalf("Retarget after Stop: %v", err)
	}
	if s := r.LocalStatus(); s != StatusIdle {
		t.Fatalf("LocalStatus after Stop+Retarget = %q, want %q (no-op)", s, StatusIdle)
	}
	if addr := nl.lastTCPAddr(); addr != "" {
		t.Fatalf("Retarget after Stop bound a listener at %q, want none", addr)
	}
}

func TestRelay_Retarget_Same_IsNoop(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	nl := &fakeNetListener{}
	hd := HostDialerFunc(net.Dial)
	r := NewRelay(nl, hd, nil)
	t.Cleanup(r.Stop)

	if err := r.Retarget(51820); err != nil {
		t.Fatalf("Retarget first: %v", err)
	}
	addr1 := nl.lastTCPAddr()

	if err := r.Retarget(51820); err != nil {
		t.Fatalf("Retarget same: %v", err)
	}
	addr2 := nl.lastTCPAddr()

	if addr1 != addr2 {
		t.Fatalf("same-port Retarget rebound listener: %q -> %q", addr1, addr2)
	}
}

// startUDPEchoApp starts a real loopback UDP listener that echoes "uack:"+data
// back to whichever peer sent each datagram. It stands in for the user's local
// UDP app. Returns its address.
func startUDPEchoApp(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("udp echo listen: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 64*1024)
		for {
			n, peer, err := pc.ReadFrom(buf)
			if n > 0 {
				_, _ = pc.WriteTo(append([]byte("uack:"), buf[:n]...), peer)
			}
			if err != nil {
				return
			}
		}
	}()
	return pc.LocalAddr().String()
}

func TestRelay_UDP_PerPeerNATAndReplies(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	echoAddr := startUDPEchoApp(t)
	nl := &fakeNetListener{}
	// Dial the UDP echo app for "udp"; the same seam serves TCP too.
	hd := HostDialerFunc(func(network, _ string) (net.Conn, error) { return net.Dial(network, echoAddr) })
	rel := NewRelay(nl, hd, nil)
	t.Cleanup(rel.Stop)

	// Short idle timeout so eviction is observable; set BEFORE Retarget.
	rel.udpIdle = 200 * time.Millisecond

	if err := rel.Retarget(51820); err != nil {
		t.Fatalf("Retarget: %v", err)
	}

	tunAddr, err := net.ResolveUDPAddr("udp", nl.lastUDPAddr())
	if err != nil {
		t.Fatalf("resolve tunnel udp addr %q: %v", nl.lastUDPAddr(), err)
	}

	// Two distinct client UDP sockets = two peers.
	p1, err := net.DialUDP("udp", nil, tunAddr)
	if err != nil {
		t.Fatalf("peer1 dial: %v", err)
	}
	t.Cleanup(func() { _ = p1.Close() })
	p2, err := net.DialUDP("udp", nil, tunAddr)
	if err != nil {
		t.Fatalf("peer2 dial: %v", err)
	}
	t.Cleanup(func() { _ = p2.Close() })
	_ = p1.SetDeadline(time.Now().Add(testTimeout))
	_ = p2.SetDeadline(time.Now().Add(testTimeout))

	if _, err := p1.Write([]byte("p1")); err != nil {
		t.Fatalf("peer1 write: %v", err)
	}
	if _, err := p2.Write([]byte("p2")); err != nil {
		t.Fatalf("peer2 write: %v", err)
	}

	// Each peer must receive ONLY its own echo (per-peer NAT isolation).
	readOne := func(name string, c *net.UDPConn, want string) {
		t.Helper()
		got := make([]byte, len(want))
		if _, err := io.ReadFull(c, got); err != nil {
			t.Fatalf("%s read: %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("%s relayed = %q, want %q", name, got, want)
		}
	}
	readOne("peer1", p1, "uack:p1")
	readOne("peer2", p2, "uack:p2")

	if s := rel.LocalStatus(); s != StatusRelaying {
		t.Fatalf("LocalStatus = %q, want %q", s, StatusRelaying)
	}

	// Stop sending: idle flows are swept beyond rel.udpIdle.
	deadline := time.Now().Add(2 * time.Second)
	for rel.natSize() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("UDP flows not evicted: natSize=%d", rel.natSize())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRelay_ConcurrentRetargetStop_NoHang(t *testing.T) {
	defer withTimeout(t, 10*time.Second)()

	echoAddr := startEchoApp(t)
	nl := &fakeNetListener{}
	hd := HostDialerFunc(func(_, _ string) (net.Conn, error) { return net.Dial("tcp", echoAddr) })
	r := NewRelay(nl, hd, nil)

	ports := []uint16{0, 1111, 2222, 3333}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				switch rand.IntN(5) {
				case 0:
					r.Stop()
				default:
					_ = r.Retarget(ports[rand.IntN(len(ports))])
				}
			}
		}()
	}
	wg.Wait()

	// End with Stop winning: deterministic final state.
	r.Stop()
	if s := r.LocalStatus(); s != StatusIdle {
		t.Fatalf("LocalStatus after final Stop = %q, want %q", s, StatusIdle)
	}
	// Retarget is now a permanent no-op; no listener should accept.
	if err := r.Retarget(1111); err != nil {
		t.Fatalf("Retarget after Stop: %v", err)
	}
	if addr := nl.lastTCPAddr(); addr != "" {
		if c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatalf("listener at %q still accepts after Stop", addr)
		}
	}
}

// writeFailUDPListener is a NetListener whose UDP PacketConn fails every WriteTo
// (a transient tunnel-side send error) while ReadFrom still works, so the relay
// receives inbound datagrams but cannot send replies back through the tunnel.
type writeFailUDPListener struct{ udpAddr string }

func (w *writeFailUDPListener) ListenTCP(_ uint16) (net.Listener, error) {
	return net.Listen("tcp", "127.0.0.1:0")
}

func (w *writeFailUDPListener) ListenUDP(_ uint16) (net.PacketConn, error) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	w.udpAddr = pc.LocalAddr().String()
	return writeFailPacketConn{PacketConn: pc}, nil
}

type writeFailPacketConn struct{ net.PacketConn }

func (writeFailPacketConn) WriteTo([]byte, net.Addr) (int, error) {
	return 0, errors.New("simulated tunnel write failure")
}

// TestRelay_UDP_TunnelWriteError_DropsFlow proves a flow whose tunnel-side
// WriteTo fails is dropped immediately (host socket closed, NAT entry removed)
// instead of lingering until idle eviction.
func TestRelay_UDP_TunnelWriteError_DropsFlow(t *testing.T) {
	defer withTimeout(t, 5*time.Second)()

	echoAddr := startUDPEchoApp(t)
	nl := &writeFailUDPListener{}
	hd := HostDialerFunc(func(network, _ string) (net.Conn, error) { return net.Dial(network, echoAddr) })
	rel := NewRelay(nl, hd, nil)
	t.Cleanup(rel.Stop)

	// Disable idle eviction so a drop can only come from the write-error path.
	rel.udpIdle = time.Hour
	if err := rel.Retarget(51820); err != nil {
		t.Fatalf("Retarget: %v", err)
	}

	tunAddr, err := net.ResolveUDPAddr("udp", nl.udpAddr)
	if err != nil {
		t.Fatalf("resolve tunnel udp addr %q: %v", nl.udpAddr, err)
	}
	p, err := net.DialUDP("udp", nil, tunAddr)
	if err != nil {
		t.Fatalf("peer dial: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	// One inbound datagram creates a flow and is echoed by the local app; the
	// reply's tunnel-side WriteTo then fails, which must drop the flow.
	if _, err := p.Write([]byte("hi")); err != nil {
		t.Fatalf("peer write: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for rel.natSize() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("flow not dropped after tunnel write error: natSize=%d", rel.natSize())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A flow was in fact created and relayed (so we exercised the drop, not a
	// no-op): status is latched at Relaying by the first inbound datagram.
	if s := rel.LocalStatus(); s != StatusRelaying {
		t.Fatalf("LocalStatus = %q, want %q (a flow must have been created)", s, StatusRelaying)
	}
}
