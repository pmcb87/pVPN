package vpn

import (
	"encoding/binary"
	"fmt"
	"net"
	"time"
)

// natPMPDialer provides a fresh datagram socket for one NAT-PMP exchange,
// bound tunnel-side, plus the gateway address to send to. The netstack
// implementation lives in Task 5 (nslistener.go).
type natPMPDialer interface {
	DialNATPMP() (net.PacketConn, net.Addr, error)
}

// netstackNATPMP implements natPMPTransport by performing the RFC-6886
// exchange over a PacketConn from dial. Proxy mode injects this into
// NewPortForwarderWithTransport, so port mapping is driven through the
// in-process netstack rather than the host network, where the gateway at
// 10.2.0.1 is unreachable.
type netstackNATPMP struct {
	dial    natPMPDialer
	timeout time.Duration
}

// natPMPOp maps a protocol name to its RFC-6886 opcode: udp -> 1, tcp -> 2.
func natPMPOp(proto string) (byte, error) {
	switch proto {
	case "udp":
		return 1, nil
	case "tcp":
		return 2, nil
	default:
		return 0, fmt.Errorf("natpmp: unknown protocol %q", proto)
	}
}

// addPortMapping performs exactly one RFC-6886 request/response exchange over a
// fresh PacketConn from the dialer. Retries, renewal and backoff are owned by
// PortForwarder.run, so this issues a single request and reads a single reply.
//
// A mapped external port of 0 is NOT an error: the lifetime-0 unmap path
// legitimately returns 0. The port != 0 check lives in the caller (mapBoth).
func (n netstackNATPMP) addPortMapping(proto string, internalPort, externalPort, lifetime int) (uint16, error) {
	op, err := natPMPOp(proto)
	if err != nil {
		return 0, err
	}

	conn, gw, err := n.dial.DialNATPMP()
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	// Request: 12 bytes, all multi-byte fields big-endian.
	req := make([]byte, 12)
	req[0] = 0  // version
	req[1] = op // opcode
	binary.BigEndian.PutUint16(req[4:6], uint16(internalPort))
	binary.BigEndian.PutUint16(req[6:8], uint16(externalPort))
	binary.BigEndian.PutUint32(req[8:12], uint32(lifetime))

	if err := conn.SetDeadline(time.Now().Add(n.timeout)); err != nil {
		return 0, fmt.Errorf("natpmp: set deadline: %w", err)
	}
	if _, err := conn.WriteTo(req, gw); err != nil {
		return 0, fmt.Errorf("natpmp: write request: %w", err)
	}

	// Response: exactly 16 bytes.
	buf := make([]byte, 16)
	nread, _, err := conn.ReadFrom(buf)
	if err != nil {
		return 0, fmt.Errorf("natpmp: read response: %w", err)
	}
	if nread < 16 {
		return 0, fmt.Errorf("natpmp: short response: %d bytes, want 16", nread)
	}
	if buf[0] != 0 {
		return 0, fmt.Errorf("natpmp: unexpected version %d", buf[0])
	}
	if wantOp := op | 0x80; buf[1] != wantOp {
		return 0, fmt.Errorf("natpmp: unexpected opcode %#x, want %#x", buf[1], wantOp)
	}
	if code := binary.BigEndian.Uint16(buf[2:4]); code != 0 {
		return 0, fmt.Errorf("natpmp: gateway returned result code %d", code)
	}

	return binary.BigEndian.Uint16(buf[10:12]), nil
}

var _ natPMPTransport = netstackNATPMP{}
