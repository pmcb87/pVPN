package vpn

import (
	"bytes"
	"encoding/base64"
	"testing"
	"time"
)

func testKey(fill byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func TestNetstackTunnelLifecycle(t *testing.T) {
	nt, err := newNetstackTunnel("wireguard", nil)
	if err != nil {
		t.Fatalf("newNetstackTunnel: %v", err)
	}

	if err := nt.Up(&TunnelConfig{
		PrivateKey: testKey(0x11),
		PublicKey:  testKey(0x22),
		Endpoint:   "127.0.0.1:51820",
		Address:    DefaultVPNAddress,
		Protocol:   "wireguard",
	}); err != nil {
		t.Fatalf("Up: %v", err)
	}

	if nt.Net() == nil {
		t.Error("Net() is nil after Up")
	}
	if got := nt.InterfaceName(); got != "" {
		t.Errorf("InterfaceName = %q, want empty", got)
	}
	if got := nt.IfIndex(); got != 0 {
		t.Errorf("IfIndex = %d, want 0", got)
	}

	st, err := nt.Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if !st.LastHandshake.IsZero() {
		t.Errorf("LastHandshake = %v, want zero", st.LastHandshake)
	}

	done := make(chan error, 1)
	go func() { done <- nt.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Close hung")
	}

	// Idempotent.
	if err := nt.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := nt.Stats(); err == nil {
		t.Error("Stats after Close should error")
	}
}

func TestNetstackTunnelBadKey(t *testing.T) {
	nt, _ := newNetstackTunnel("wireguard", nil)
	err := nt.Up(&TunnelConfig{PrivateKey: "nope", PublicKey: testKey(1), Endpoint: "127.0.0.1:1", Address: DefaultVPNAddress})
	if err == nil {
		_ = nt.Close()
		t.Fatal("expected error for bad key")
	}
}

func TestNetstackTunnelStealthEmptySNI(t *testing.T) {
	nt, _ := newNetstackTunnel("stealth", nil)
	if err := nt.Up(&TunnelConfig{
		PrivateKey: testKey(0x11),
		PublicKey:  testKey(0x22),
		Address:    DefaultVPNAddress,
		ServerIP:   "127.0.0.1",
		Protocol:   "stealth",
	}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- nt.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Close hung")
	}
}
