package proxy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// SOCKS5 (RFC 1928) constants.
const (
	socksVersion = 0x05

	methodNoAuth     = 0x00
	methodNoAcceptab = 0xFF

	cmdConnect      = 0x01
	cmdBind         = 0x02
	cmdUDPAssociate = 0x03

	atypIPv4   = 0x01
	atypDomain = 0x03
	atypIPv6   = 0x04

	repSuccess          = 0x00
	repGeneralFailure   = 0x01
	repCmdNotSupported  = 0x07
	repAtypNotSupported = 0x08

	handshakeTimeout = 10 * time.Second
	udpLookupTimeout = 10 * time.Second
	maxUDPDatagram   = 64 * 1024
)

var errAtypNotSupported = errors.New("socks5: address type not supported")

// ServeSOCKS5Conn handles one SOCKS5 client connection end to end (no-auth,
// CONNECT and UDP ASSOCIATE) and closes c when done. Every outbound connection
// is dialed through the Dialer returned by dp; if dp returns nil (tunnel down)
// the request fails rather than falling back to the host network.
func ServeSOCKS5Conn(ctx context.Context, c net.Conn, dp DialerProvider) error {
	defer func() { _ = c.Close() }()
	// Unblock any pending I/O when the caller cancels.
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()

	// Bound the handshake so an idle or slow client can't pin this goroutine.
	_ = c.SetReadDeadline(time.Now().Add(handshakeTimeout))
	methods, err := parseGreeting(c)
	if err != nil {
		return err
	}
	method := byte(methodNoAcceptab)
	for _, m := range methods {
		if m == methodNoAuth {
			method = methodNoAuth
			break
		}
	}
	if _, err := c.Write([]byte{socksVersion, method}); err != nil {
		return fmt.Errorf("socks5: write greeting reply: %w", err)
	}
	if method == methodNoAcceptab {
		return errors.New("socks5: no acceptable authentication method")
	}

	cmd, atyp, host, port, err := parseRequest(c)
	if err != nil {
		if errors.Is(err, errAtypNotSupported) {
			_, _ = c.Write(encodeReply(repAtypNotSupported, nil))
		}
		return err
	}
	if cmd != cmdConnect && cmd != cmdUDPAssociate {
		_, _ = c.Write(encodeReply(repCmdNotSupported, nil))
		return fmt.Errorf("socks5: command 0x%02x not supported", cmd)
	}
	d := dp()
	if d == nil {
		_, _ = c.Write(encodeReply(repGeneralFailure, nil))
		return errors.New("socks5: tunnel is down")
	}

	switch cmd {
	case cmdConnect:
		return handleConnect(ctx, c, d, atyp, host, port)
	default:
		return handleUDPAssociate(ctx, c, d)
	}
}

func handleConnect(ctx context.Context, c net.Conn, d Dialer, atyp byte, host string, port uint16) error {
	if atyp == atypIPv6 {
		_, _ = c.Write(encodeReply(repAtypNotSupported, nil))
		return errAtypNotSupported
	}
	target := net.JoinHostPort(host, strconv.Itoa(int(port)))
	remote, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		_, _ = c.Write(encodeReply(repGeneralFailure, nil))
		return fmt.Errorf("socks5: dial %s: %w", target, err)
	}
	defer func() { _ = remote.Close() }()
	// On cancel (e.g. tunnel reconnect) close the tunnel side too, so the
	// relay ends instead of blocking on remote.Read.
	stop := context.AfterFunc(ctx, func() { _ = remote.Close() })
	defer stop()
	if _, err := c.Write(encodeReply(repSuccess, nil)); err != nil {
		return fmt.Errorf("socks5: write reply: %w", err)
	}
	_ = c.SetReadDeadline(time.Time{})
	relay(c, remote)
	return nil
}

// closeWriter is implemented by conns that support half-close (TCP, gonet).
type closeWriter interface{ CloseWrite() error }

// relay copies bytes both ways between a and b until both directions finish.
// When one direction ends, the destination is half-closed if supported;
// otherwise both conns are closed. Both are closed on return.
func relay(a, b net.Conn) {
	defer func() { _ = a.Close() }()
	defer func() { _ = b.Close() }()
	var wg sync.WaitGroup
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
			return
		}
		_ = a.Close()
		_ = b.Close()
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}

func handleUDPAssociate(ctx context.Context, c net.Conn, d Dialer) error {
	tun, err := d.DialUDP()
	if err != nil {
		_, _ = c.Write(encodeReply(repGeneralFailure, nil))
		return fmt.Errorf("socks5: tunnel udp: %w", err)
	}
	local, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		_ = tun.Close()
		_, _ = c.Write(encodeReply(repGeneralFailure, nil))
		return fmt.Errorf("socks5: local udp relay: %w", err)
	}
	if _, err := c.Write(encodeReply(repSuccess, local.LocalAddr())); err != nil {
		_ = tun.Close()
		_ = local.Close()
		return fmt.Errorf("socks5: write reply: %w", err)
	}

	_ = c.SetReadDeadline(time.Time{})
	// assocCtx ends with the control connection so in-flight lookups unblock.
	assocCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(3)
	// The association lives as long as the TCP control connection.
	go func() {
		defer wg.Done()
		_, _ = io.Copy(io.Discard, c)
		cancel()
		_ = tun.Close()
		_ = local.Close()
	}()
	var client atomic.Pointer[net.UDPAddr]
	go func() {
		defer wg.Done()
		udpUpstream(assocCtx, local, tun, d, &client)
	}()
	go func() {
		defer wg.Done()
		udpDownstream(local, tun, &client)
	}()
	wg.Wait()
	return nil
}

// udpUpstream relays datagrams from the SOCKS client to the tunnel.
func udpUpstream(ctx context.Context, local *net.UDPConn, tun net.PacketConn, d Dialer, client *atomic.Pointer[net.UDPAddr]) {
	buf := make([]byte, maxUDPDatagram)
	for {
		n, from, err := local.ReadFromUDP(buf)
		if err != nil {
			return
		}
		// Learn the client's address from its first datagram, then pin to it.
		if cur := client.Load(); cur == nil {
			client.CompareAndSwap(nil, from)
		}
		if cur := client.Load(); cur == nil || !cur.IP.Equal(from.IP) || cur.Port != from.Port {
			continue
		}
		dst, data, ok := resolveUDPDest(ctx, d, buf[:n])
		if !ok {
			continue
		}
		_, _ = tun.WriteTo(data, dst)
	}
}

// udpDownstream relays tunnel replies back to the SOCKS client, wrapped in the
// SOCKS UDP header.
func udpDownstream(local *net.UDPConn, tun net.PacketConn, client *atomic.Pointer[net.UDPAddr]) {
	buf := make([]byte, maxUDPDatagram)
	for {
		n, from, err := tun.ReadFrom(buf)
		if err != nil {
			return
		}
		dst := client.Load()
		if dst == nil {
			continue
		}
		ip, port, ok := addrIPPort(from)
		if !ok {
			continue
		}
		pkt := append(encodeUDPHeader(ip, port), buf[:n]...)
		_, _ = local.WriteToUDP(pkt, dst)
	}
}

// resolveUDPDest parses a client datagram and returns the tunnel-side
// destination and payload. It returns ok=false for datagrams that must be
// dropped (fragmented, malformed, IPv6, unresolvable).
func resolveUDPDest(ctx context.Context, d Dialer, pkt []byte) (*net.UDPAddr, []byte, bool) {
	frag, atyp, host, port, data, err := parseUDPDatagram(pkt)
	if err != nil || frag != 0 {
		return nil, nil, false
	}
	var ip net.IP
	switch atyp {
	case atypIPv4:
		ip = net.ParseIP(host)
	case atypDomain:
		lctx, cancel := context.WithTimeout(ctx, udpLookupTimeout)
		addrs, err := d.LookupHost(lctx, host)
		cancel()
		if err != nil {
			return nil, nil, false
		}
		for _, a := range addrs {
			if p := net.ParseIP(a); p != nil && p.To4() != nil {
				ip = p
				break
			}
		}
	}
	if ip == nil || ip.To4() == nil {
		return nil, nil, false
	}
	return &net.UDPAddr{IP: ip.To4(), Port: int(port)}, data, true
}

// parseGreeting reads VER NMETHODS METHODS... and returns the offered methods.
func parseGreeting(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, fmt.Errorf("socks5: read greeting: %w", err)
	}
	if hdr[0] != socksVersion {
		return nil, fmt.Errorf("socks5: unsupported version 0x%02x", hdr[0])
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(r, methods); err != nil {
		return nil, fmt.Errorf("socks5: read methods: %w", err)
	}
	return methods, nil
}

// parseRequest reads VER CMD RSV ATYP DST.ADDR DST.PORT. For an unknown ATYP it
// returns errAtypNotSupported (the address length is unknown, so nothing more
// is consumed). IPv6 addresses are parsed and returned as text.
func parseRequest(r io.Reader) (cmd, atyp byte, host string, port uint16, err error) {
	var hdr [4]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, "", 0, fmt.Errorf("socks5: read request: %w", err)
	}
	if hdr[0] != socksVersion {
		return 0, 0, "", 0, fmt.Errorf("socks5: unsupported version 0x%02x", hdr[0])
	}
	cmd, atyp = hdr[1], hdr[3]
	switch atyp {
	case atypIPv4, atypIPv6:
		ip := make(net.IP, 4)
		if atyp == atypIPv6 {
			ip = make(net.IP, 16)
		}
		if _, err = io.ReadFull(r, ip); err != nil {
			return 0, 0, "", 0, fmt.Errorf("socks5: read address: %w", err)
		}
		host = ip.String()
	case atypDomain:
		var l [1]byte
		if _, err = io.ReadFull(r, l[:]); err != nil {
			return 0, 0, "", 0, fmt.Errorf("socks5: read address: %w", err)
		}
		name := make([]byte, l[0])
		if _, err = io.ReadFull(r, name); err != nil {
			return 0, 0, "", 0, fmt.Errorf("socks5: read address: %w", err)
		}
		host = string(name)
	default:
		return 0, 0, "", 0, errAtypNotSupported
	}
	var p [2]byte
	if _, err = io.ReadFull(r, p[:]); err != nil {
		return 0, 0, "", 0, fmt.Errorf("socks5: read port: %w", err)
	}
	return cmd, atyp, host, binary.BigEndian.Uint16(p[:]), nil
}

// parseUDPDatagram parses RSV(2) FRAG ATYP DST.ADDR DST.PORT DATA.
func parseUDPDatagram(b []byte) (frag, atyp byte, host string, port uint16, data []byte, err error) {
	if len(b) < 4 || b[0] != 0 || b[1] != 0 {
		return 0, 0, "", 0, nil, errors.New("socks5: malformed udp datagram")
	}
	frag, atyp = b[2], b[3]
	b = b[4:]
	switch atyp {
	case atypIPv4, atypIPv6:
		l := 4
		if atyp == atypIPv6 {
			l = 16
		}
		if len(b) < l {
			return 0, 0, "", 0, nil, errors.New("socks5: short udp datagram")
		}
		host = net.IP(b[:l]).String()
		b = b[l:]
	case atypDomain:
		if len(b) < 1 || len(b) < 1+int(b[0]) {
			return 0, 0, "", 0, nil, errors.New("socks5: short udp datagram")
		}
		host = string(b[1 : 1+int(b[0])])
		b = b[1+int(b[0]):]
	default:
		return 0, 0, "", 0, nil, errAtypNotSupported
	}
	if len(b) < 2 {
		return 0, 0, "", 0, nil, errors.New("socks5: short udp datagram")
	}
	return frag, atyp, host, binary.BigEndian.Uint16(b[:2]), b[2:], nil
}

// addrIPPort extracts the IP and port from a net.Addr.
func addrIPPort(a net.Addr) (net.IP, uint16, bool) {
	if u, ok := a.(*net.UDPAddr); ok && u != nil {
		return u.IP, uint16(u.Port), true
	}
	if t, ok := a.(*net.TCPAddr); ok && t != nil {
		return t.IP, uint16(t.Port), true
	}
	if a == nil {
		return nil, 0, false
	}
	h, p, err := net.SplitHostPort(a.String())
	if err != nil {
		return nil, 0, false
	}
	ip := net.ParseIP(h)
	pn, err := strconv.ParseUint(p, 10, 16)
	if ip == nil || err != nil {
		return nil, 0, false
	}
	return ip, uint16(pn), true
}

// encodeReply builds a SOCKS5 reply. A nil or unparseable addr yields
// BND 0.0.0.0:0.
func encodeReply(rep byte, addr net.Addr) []byte {
	ip, port, ok := addrIPPort(addr)
	if !ok {
		ip, port = net.IPv4zero, 0
	}
	return encodeReplyHostPort(rep, ip, port)
}

// encodeReplyHostPort builds VER REP RSV ATYP BND.ADDR BND.PORT.
func encodeReplyHostPort(rep byte, ip net.IP, port uint16) []byte {
	return append([]byte{socksVersion, rep, 0x00}, encodeAddr(ip, port)...)
}

// encodeUDPHeader builds RSV(2) FRAG ATYP ADDR PORT for a downstream datagram.
func encodeUDPHeader(ip net.IP, port uint16) []byte {
	return append([]byte{0x00, 0x00, 0x00}, encodeAddr(ip, port)...)
}

// encodeAddr encodes ATYP ADDR PORT.
func encodeAddr(ip net.IP, port uint16) []byte {
	var b []byte
	if v4 := ip.To4(); v4 != nil {
		b = append([]byte{atypIPv4}, v4...)
	} else if v6 := ip.To16(); v6 != nil {
		b = append([]byte{atypIPv6}, v6...)
	} else {
		b = append([]byte{atypIPv4}, 0, 0, 0, 0)
	}
	return binary.BigEndian.AppendUint16(b, port)
}
