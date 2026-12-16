package vpn

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn/bindtest"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/YourDoritos/pvpn/internal/proxy"
)

// This file proves proxy-mode port forwarding carries real traffic end to end
// over a real in-process WireGuard tunnel, with no network, root, or Proton
// account. It complements proxy_e2e_test.go (the SOCKS5/HTTP forward path) by
// exercising the INBOUND port-forward stack:
//
//  1. NAT-PMP over the netstack: a fake NAT-PMP responder on the SERVER netstack
//     (10.2.0.1:5351) answers the client's netstackNATPMP request, proving the
//     RFC-6886 datagram traverses the tunnel to the gateway and the reply
//     returns.
//  2. Inbound relay: a proxy.Relay listens on the CLIENT netstack at
//     10.2.0.2:<extPort>; the SERVER netstack plays the external peer and dials
//     that port THROUGH the tunnel; the relay forwards to a real host-loopback
//     echo app and bytes round-trip for both TCP and UDP.
//
// Unlike newE2EHarness (which discards the server netstack), this test needs
// BOTH netstacks, so it builds its own two-device tunnel following the exact
// pattern of newE2EHarness. The package-level helpers (waitDevicesQuiescent,
// closeDeviceWithTimeout, lastHandshakeTime, serveTCPEcho, serveUDPEcho,
// assertEcho) and the e2e* constants are reused from proxy_e2e_test.go.

// newPFTunnel builds a two-device bindtest WireGuard tunnel exactly like
// newE2EHarness, but keeps BOTH the client (cnet) and server (snet) netstacks
// and runs no fake services or proxy of its own. It blocks until the tunnel has
// handshaked, and registers the device teardown via t.Cleanup FIRST so (because
// t.Cleanup is LIFO) it runs LAST — after any relay/listener cleanups the
// caller registers afterwards. It returns the two netstacks and their IPs.
func newPFTunnel(t *testing.T) (cnet, snet *netstack.Net, clientIP, serverIP netip.Addr) {
	t.Helper()

	clientIP = netip.MustParseAddr(e2eClientAddr)
	serverIP = netip.MustParseAddr(e2eServerAddr)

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

	// In-memory binds (no UDP). bindtest wires binds[0] -> "127.0.0.1:1" and
	// binds[1] -> "127.0.0.1:2"; both channel pairs are symmetric so traffic
	// flows either way once each side roams on the first received packet. The
	// server peer's allowed_ip=10.2.0.2/32 is what lets the server route inbound
	// packets to the client — essential for the inbound-relay half.
	binds := bindtest.NewChannelBinds()

	clientCfg := fmt.Sprintf(
		"private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:1\nallowed_ip=0.0.0.0/0\n",
		hex.EncodeToString(clientPriv[:]), hex.EncodeToString(serverPub[:]),
	)
	serverCfg := fmt.Sprintf(
		"private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:2\nallowed_ip=10.2.0.2/32\n",
		hex.EncodeToString(serverPriv[:]), hex.EncodeToString(clientPub[:]),
	)

	// Client netstack: address 10.2.0.2, DNS 10.2.0.1 (unused here).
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

	// Both ends up: enable keepalive only on the client, which fires a single
	// clean handshake initiation client -> server (the server learns the client
	// endpoint by roaming on that first packet).
	if err := cdev.IpcSet(fmt.Sprintf("public_key=%s\npersistent_keepalive_interval=1\n", hex.EncodeToString(serverPub[:]))); err != nil {
		cdev.Close()
		sdev.Close()
		t.Fatalf("enable client keepalive: %v", err)
	}

	// Register device teardown FIRST so it runs LAST (t.Cleanup is LIFO): the
	// caller registers rel.Stop()/listener closes AFTER, so those run FIRST,
	// closing the relay's tunnel-side listeners before the netstacks go away.
	// Disable keepalive, wait for both devices to go quiet (so gVisor has no
	// in-flight packets racing netTun.Close), then close each device.
	t.Cleanup(func() {
		_ = cdev.IpcSet(fmt.Sprintf(
			"public_key=%s\npersistent_keepalive_interval=0\n",
			hex.EncodeToString(serverPub[:]),
		))
		waitDevicesQuiescent(t, cdev, sdev)
		closeDeviceWithTimeout(t, cdev)
		closeDeviceWithTimeout(t, sdev)
	})

	// Wait for the handshake. No DNS server here (unlike newE2EHarness): a live
	// handshake is enough; traffic flows once handshaked.
	deadline := time.Now().Add(15 * time.Second)
	for {
		hs, herr := lastHandshakeTime(cdev)
		if herr == nil && !hs.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("handshake did not complete within 15s (last err: %v)", herr)
		}
		time.Sleep(50 * time.Millisecond)
	}

	return cnet, snet, clientIP, serverIP
}

// TestPFRelayE2E proves inbound port forwarding end to end over a real tunnel:
// NAT-PMP through the netstack, then the proxy.Relay carrying inbound TCP and
// UDP from the server netstack (the "external peer") to a host loopback echo.
func TestPFRelayE2E(t *testing.T) {
	const extPort uint16 = 40000

	cnet, snet, clientIP, serverIP := newPFTunnel(t)

	// --- Part A: NAT-PMP over the netstack -------------------------------
	//
	// Fake NAT-PMP responder on the server netstack at 10.2.0.1:5351 (the
	// gateway nsNATPMPDialer sends to). It answers each request with a valid
	// 16-byte response advertising extPort as the external port.
	pmpConn, err := snet.ListenUDPAddrPort(netip.AddrPortFrom(serverIP, 5351))
	if err != nil {
		t.Fatalf("listen fake NAT-PMP responder: %v", err)
	}
	t.Cleanup(func() { _ = pmpConn.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, rerr := pmpConn.ReadFrom(buf)
			if rerr != nil {
				return // conn closed in cleanup
			}
			if n < 12 {
				continue
			}
			req := buf[:n]
			resp := make([]byte, 16)
			resp[0] = 0                               // version
			resp[1] = req[1] | 0x80                   // opcode | response bit
			binary.BigEndian.PutUint16(resp[2:4], 0)  // result code: ok
			binary.BigEndian.PutUint32(resp[4:8], 42) // epoch (any)
			copy(resp[8:10], req[4:6])                // echo internal port
			binary.BigEndian.PutUint16(resp[10:12], extPort)
			binary.BigEndian.PutUint32(resp[12:16], 60) // lifetime
			_, _ = pmpConn.WriteTo(resp, from)
		}
	}()

	tr := netstackNATPMP{dial: nsNATPMPDialer{n: cnet, localV4: clientIP}, timeout: 5 * time.Second}
	got, err := tr.addPortMapping("udp", 0, 0, 60)
	if err != nil {
		t.Fatalf("NAT-PMP addPortMapping over tunnel: %v", err)
	}
	if got != extPort {
		t.Fatalf("NAT-PMP external port = %d, want %d", got, extPort)
	}

	// --- Part B: inbound relay (TCP + UDP) -------------------------------
	//
	// Real HOST loopback echo apps (the relay's HostDialer uses the real OS
	// network, not the netstack).
	tcpEcho, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen host tcp echo: %v", err)
	}
	t.Cleanup(func() { _ = tcpEcho.Close() })
	go serveTCPEcho(tcpEcho)
	tcpEchoAddr := tcpEcho.Addr().String()

	udpEcho, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen host udp echo: %v", err)
	}
	t.Cleanup(func() { _ = udpEcho.Close() })
	go serveUDPEcho(udpEcho)
	udpEchoAddr := udpEcho.LocalAddr().String()

	// The relay listens on the CLIENT netstack and dials the host echo apps.
	hd := proxy.HostDialerFunc(func(network, _ string) (net.Conn, error) {
		if network == "udp" {
			return net.Dial("udp", udpEchoAddr)
		}
		return net.Dial("tcp", tcpEchoAddr)
	})
	rel := proxy.NewRelay(nsListener{n: cnet, localV4: clientIP}, hd, nil)
	if err := rel.Retarget(extPort); err != nil {
		t.Fatalf("relay Retarget(%d): %v", extPort, err)
	}
	// Registered AFTER the device teardown (LIFO) so rel.Stop runs BEFORE the
	// devices close, tearing down the relay's tunnel-side listeners first.
	t.Cleanup(func() { rel.Stop() })

	// TCP inbound: the server netstack dials the client's forwarded port through
	// the tunnel; the relay forwards to the host TCP echo; assert bytes return.
	t.Run("InboundTCP", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		conn, err := snet.DialContextTCPAddrPort(ctx, netip.AddrPortFrom(clientIP, extPort))
		if err != nil {
			t.Fatalf("server netstack dial client %s:%d: %v", clientIP, extPort, err)
		}
		assertEcho(t, conn, []byte("inbound-tcp-hello"))

		if s := rel.LocalStatus(); s != proxy.StatusRelaying {
			t.Fatalf("relay LocalStatus = %q, want %q", s, proxy.StatusRelaying)
		}
	})

	// UDP inbound: the server netstack dials (connected) the client's forwarded
	// port; the relay builds a host-side UDP socket to the echo and routes the
	// reply back; assert the datagram round-trips.
	t.Run("InboundUDP", func(t *testing.T) {
		uconn, err := snet.DialUDPAddrPort(
			netip.AddrPortFrom(serverIP, 0),
			netip.AddrPortFrom(clientIP, extPort),
		)
		if err != nil {
			t.Fatalf("server netstack dial udp client %s:%d: %v", clientIP, extPort, err)
		}
		defer func() { _ = uconn.Close() }()
		_ = uconn.SetDeadline(time.Now().Add(10 * time.Second))

		payload := []byte("inbound-udp-hello")
		if _, err := uconn.Write(payload); err != nil {
			t.Fatalf("write udp datagram through tunnel: %v", err)
		}
		buf := make([]byte, 64*1024)
		n, err := uconn.Read(buf)
		if err != nil {
			t.Fatalf("read udp echo through tunnel: %v", err)
		}
		if !bytes.Equal(buf[:n], payload) {
			t.Fatalf("udp echo mismatch: got %q want %q", buf[:n], payload)
		}
	})
}
