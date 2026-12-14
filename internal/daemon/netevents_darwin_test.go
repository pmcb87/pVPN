//go:build darwin

package daemon

import (
	"testing"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func TestWakeGapExceeded(t *testing.T) {
	if !wakeGapExceeded(65*time.Second, 5*time.Second, 30*time.Second) {
		t.Error("65s wall vs 5s mono must exceed a 30s threshold")
	}
	if wakeGapExceeded(6*time.Second, 5*time.Second, 30*time.Second) {
		t.Error("normal 1s drift must not be read as a wake")
	}
	if wakeGapExceeded(5*time.Second, 6*time.Second, 30*time.Second) {
		t.Error("negative gap (clock went backwards) must not trigger")
	}
}

func TestShouldTriggerRouteEvent(t *testing.T) {
	const ownPID = 4242
	// Our own route edit: ignore.
	own := &route.RouteMessage{Type: unix.RTM_ADD, ID: uintptr(ownPID)}
	if shouldTriggerRouteEvent(own, ownPID) {
		t.Error("route edits from our own pid must be ignored")
	}
	// A foreign route change: trigger.
	foreign := &route.RouteMessage{Type: unix.RTM_DELETE, ID: uintptr(ownPID + 1)}
	if !shouldTriggerRouteEvent(foreign, ownPID) {
		t.Error("foreign RTM_DELETE must trigger")
	}
	// Link up/down and addr changes always trigger.
	if !shouldTriggerRouteEvent(&route.InterfaceMessage{Type: unix.RTM_IFINFO}, ownPID) {
		t.Error("RTM_IFINFO must trigger")
	}
	if !shouldTriggerRouteEvent(&route.InterfaceAddrMessage{Type: unix.RTM_NEWADDR}, ownPID) {
		t.Error("RTM_NEWADDR must trigger")
	}
}

// TestDarwinMonitors_StartStop is a smoke test: real PF_ROUTE / wake events
// need a live system, so this only asserts the live monitors start and stop
// cleanly (no goroutine leak, no panic on double-stop).
func TestDarwinMonitors_StartStop(t *testing.T) {
	n := newNetworkMonitor(func() {})
	s := newSleepMonitor(func() {})
	n.Stop()
	s.Stop()
	n.Stop() // double-stop must not panic
}

func TestDispatchRouteBuf_KicksOnForeignEvent(t *testing.T) {
	m := &route.RouteMessage{
		Version: unix.RTM_VERSION, Type: unix.RTM_DELETE, ID: 999, Seq: 1,
		Addrs: make([]route.Addr, unix.RTAX_MAX),
	}
	buf, err := m.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	kicked := false
	dispatchRouteBuf(buf, 1, func() { kicked = true })
	if !kicked {
		t.Error("a foreign route message in the buffer must kick onChange")
	}
}
