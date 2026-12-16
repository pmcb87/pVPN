package vpn

// Seam tests for the NAT-PMP transport abstraction and the onPort
// callback. These exercise the injection points M4 relies on for proxy
// mode without sending any real NAT-PMP datagrams: the transport is a
// fake and setPort is driven directly.

import (
	"reflect"
	"sync"
	"testing"
)

// fakeTransport returns a fixed external port for every mapping request,
// for both "udp" and "tcp". It is stateless and therefore safe to call
// concurrently from the background loop and the test goroutine.
type fakeTransport struct {
	external uint16
}

func (f fakeTransport) addPortMapping(proto string, internalPort, externalPort, lifetime int) (uint16, error) {
	return f.external, nil
}

// TestPortForwarder_UsesInjectedTransport proves mapBoth drives the
// injected transport rather than a hardcoded go-nat-pmp client: a fake
// returning 40000 for both protocols must yield (40000, true, nil).
func TestPortForwarder_UsesInjectedTransport(t *testing.T) {
	pf := NewPortForwarderWithTransport(func(string) {}, fakeTransport{external: 40000})
	defer pf.Stop()

	port, both, err := pf.mapBoth()
	if err != nil {
		t.Fatalf("mapBoth returned error: %v", err)
	}
	if port != 40000 {
		t.Errorf("mapBoth port = %d, want 40000", port)
	}
	if !both {
		t.Error("mapBoth both = false, want true (fake grants the same port for TCP)")
	}
}

// TestPortForwarder_OnPortFiresOnChangeOnly proves the onPort callback
// fires only when the port VALUE changes (including the transition to 0),
// and never for a repeated value or a protocol-only change.
func TestPortForwarder_OnPortFiresOnChangeOnly(t *testing.T) {
	pf := &PortForwarder{}

	var (
		mu   sync.Mutex
		seen []uint16
	)
	pf.SetOnPort(func(port uint16, protocols string) {
		mu.Lock()
		seen = append(seen, port)
		mu.Unlock()
	})

	pf.setPort(40000, true) // 0 -> 40000: fires 40000
	pf.setPort(40000, true) // unchanged: no fire
	pf.setPort(40001, true) // 40000 -> 40001: fires 40001
	pf.setPort(0, false)    // 40001 -> 0: fires 0

	mu.Lock()
	defer mu.Unlock()
	want := []uint16{40000, 40001, 0}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("onPort observed %v, want %v", seen, want)
	}
}
