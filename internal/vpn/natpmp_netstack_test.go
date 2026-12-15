package vpn

// Tests for the minimal RFC-6886 NAT-PMP client. They drive it against a
// fake responder on real loopback UDP sockets, so no netstack is needed: the
// dialer hands out ordinary 127.0.0.1 sockets and a goroutine plays the
// gateway, echoing the request opcode and replying with a configurable result
// code and external port.

import (
	"encoding/binary"
	"net"
	"sync"
	"testing"
	"time"
)

// fakeDialer stands up a NAT-PMP responder on a real loopback UDP socket and
// hands out fresh client sockets pointed at it. It records what the last
// request carried so tests can assert the wire encoding, and it is
// configurable: code and external shape the reply, and reply=false makes it
// silent so the client's read deadline fires (the timeout path).
type fakeDialer struct {
	resp     net.PacketConn
	external uint16
	code     uint16
	reply    bool

	mu          sync.Mutex
	gotOp       byte
	gotInternal uint16
	gotExternal uint16
	gotLifetime uint32
}

func newFakeDialer(t *testing.T, external, code uint16, reply bool) *fakeDialer {
	t.Helper()
	resp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen responder: %v", err)
	}
	d := &fakeDialer{resp: resp, external: external, code: code, reply: reply}
	go d.serve()
	t.Cleanup(func() { _ = resp.Close() })
	return d
}

// serve plays the gateway: read a request, record its fields, and (unless
// silenced) reply with a well-formed 16-byte response that echoes the request
// opcode with the high bit set.
func (d *fakeDialer) serve() {
	buf := make([]byte, 32)
	for {
		n, addr, err := d.resp.ReadFrom(buf)
		if err != nil {
			return // socket closed by cleanup
		}
		if n < 12 {
			continue
		}
		d.mu.Lock()
		d.gotOp = buf[1]
		d.gotInternal = binary.BigEndian.Uint16(buf[4:6])
		d.gotExternal = binary.BigEndian.Uint16(buf[6:8])
		d.gotLifetime = binary.BigEndian.Uint32(buf[8:12])
		d.mu.Unlock()

		if !d.reply {
			continue
		}
		out := make([]byte, 16)
		out[0] = 0
		out[1] = buf[1] | 0x80
		binary.BigEndian.PutUint16(out[2:4], d.code)
		// epoch [4:8] left zero
		binary.BigEndian.PutUint16(out[8:10], binary.BigEndian.Uint16(buf[4:6]))
		binary.BigEndian.PutUint16(out[10:12], d.external)
		binary.BigEndian.PutUint32(out[12:16], binary.BigEndian.Uint32(buf[8:12]))
		_, _ = d.resp.WriteTo(out, addr)
	}
}

// DialNATPMP returns a fresh client socket and the responder's address.
func (d *fakeDialer) DialNATPMP() (net.PacketConn, net.Addr, error) {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	return c, d.resp.LocalAddr(), nil
}

func (d *fakeDialer) last() (op byte, internal, external uint16, lifetime uint32) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gotOp, d.gotInternal, d.gotExternal, d.gotLifetime
}

var _ natPMPDialer = (*fakeDialer)(nil)

// TestNetstackNATPMP_Success: a result-0 reply with external 12345 yields
// (12345, nil), udp sends op 1, and a follow-up tcp request sends op 2.
func TestNetstackNATPMP_Success(t *testing.T) {
	d := newFakeDialer(t, 12345, 0, true)
	tr := netstackNATPMP{dial: d, timeout: time.Second}

	got, err := tr.addPortMapping("udp", 0, 0, 60)
	if err != nil {
		t.Fatalf("addPortMapping udp: %v", err)
	}
	if got != 12345 {
		t.Errorf("mapped external = %d, want 12345", got)
	}
	op, internal, _, lifetime := d.last()
	if op != 1 {
		t.Errorf("responder saw op %d, want 1 (udp)", op)
	}
	if internal != 0 {
		t.Errorf("responder saw internal port %d, want 0", internal)
	}
	if lifetime != 60 {
		t.Errorf("responder saw lifetime %d, want 60", lifetime)
	}

	// A tcp request must carry op 2.
	if _, err := tr.addPortMapping("tcp", 0, 0, 60); err != nil {
		t.Fatalf("addPortMapping tcp: %v", err)
	}
	if op, _, _, _ := d.last(); op != 2 {
		t.Errorf("responder saw op %d, want 2 (tcp)", op)
	}
}

// TestNetstackNATPMP_ResultCodeError: a non-zero result code is an error, and
// the returned port is 0.
func TestNetstackNATPMP_ResultCodeError(t *testing.T) {
	d := newFakeDialer(t, 12345, 2, true)
	tr := netstackNATPMP{dial: d, timeout: time.Second}

	got, err := tr.addPortMapping("udp", 0, 0, 60)
	if err == nil {
		t.Fatal("addPortMapping with result code 2 returned nil error")
	}
	if got != 0 {
		t.Errorf("port = %d on error, want 0", got)
	}
}

// TestNetstackNATPMP_Timeout: with no reply, the exchange gives up near the
// configured timeout rather than hanging.
func TestNetstackNATPMP_Timeout(t *testing.T) {
	d := newFakeDialer(t, 0, 0, false) // responder reads but never replies
	tr := netstackNATPMP{dial: d, timeout: 200 * time.Millisecond}

	start := time.Now()
	got, err := tr.addPortMapping("udp", 0, 0, 60)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("addPortMapping without a reply returned nil error, want timeout")
	}
	if got != 0 {
		t.Errorf("port = %d on timeout, want 0", got)
	}
	if elapsed > time.Second {
		t.Errorf("addPortMapping took %v, want it to give up near the 200ms timeout", elapsed)
	}
}

// TestNetstackNATPMP_UnmapReturnsZeroOK: the lifetime-0 unmap path legitimately
// gets external 0 back, which is success, not an error.
func TestNetstackNATPMP_UnmapReturnsZeroOK(t *testing.T) {
	d := newFakeDialer(t, 0, 0, true) // external 0, result 0
	tr := netstackNATPMP{dial: d, timeout: time.Second}

	got, err := tr.addPortMapping("udp", 0, 0, 0)
	if err != nil {
		t.Fatalf("unmap (lifetime 0) returned error: %v", err)
	}
	if got != 0 {
		t.Errorf("unmap port = %d, want 0", got)
	}
	if _, _, _, lifetime := d.last(); lifetime != 0 {
		t.Errorf("responder saw lifetime %d, want 0", lifetime)
	}
}
