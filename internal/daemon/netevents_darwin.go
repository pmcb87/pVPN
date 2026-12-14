//go:build darwin

package daemon

import (
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// wakeThreshold: a wall-vs-monotonic gap larger than this between 5s ticks
// means the machine slept (spec §8.5). No cgo.
const wakeThreshold = 30 * time.Second

// wakeGapExceeded reports whether wall-clock elapsed outran monotonic
// elapsed by more than threshold (i.e. the process was frozen/suspended).
func wakeGapExceeded(wallDelta, monoDelta, threshold time.Duration) bool {
	return wallDelta-monoDelta > threshold
}

// shouldTriggerRouteEvent decides whether one parsed PF_ROUTE message is a
// real external network change worth a reconnect check. Route edits whose
// sender pid is our own are our own route churn and must be ignored to
// avoid a feedback loop (spec §8.5); interface and address changes always
// count.
func shouldTriggerRouteEvent(m route.Message, ownPID int) bool {
	switch v := m.(type) {
	case *route.RouteMessage:
		if v.Type != unix.RTM_ADD && v.Type != unix.RTM_DELETE {
			return false
		}
		return v.ID != uintptr(ownPID)
	case *route.InterfaceMessage: // RTM_IFINFO
		return true
	case *route.InterfaceAddrMessage: // RTM_NEWADDR / RTM_DELADDR
		return true
	default:
		return false
	}
}

// dispatchRouteBuf parses a raw AF_ROUTE read and calls kick once if any
// message qualifies under shouldTriggerRouteEvent. Parse errors are
// ignored (a partial/foreign message is not worth failing the loop).
func dispatchRouteBuf(buf []byte, ownPID int, kick func()) {
	msgs, err := route.ParseRIB(route.RIBTypeRoute, buf)
	if err != nil {
		return
	}
	for _, m := range msgs {
		if shouldTriggerRouteEvent(m, ownPID) {
			kick()
			return
		}
	}
}

// M2 (Task 11): replace these stubs with the real PF_ROUTE / wake monitors.
func newNetworkMonitor(onChange func()) netEvents { return noopEvents{} }
func newSleepMonitor(onWake func()) netEvents     { return noopEvents{} }
