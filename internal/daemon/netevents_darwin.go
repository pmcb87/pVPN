//go:build darwin

package daemon

import (
	"log"
	"os"
	"sync"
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

// darwinNetMon watches a PF_ROUTE socket for external network topology
// changes (route add/delete, interface up/down, address lease changes) and
// debounces a flurry of kernel messages onto a single onChange call, the
// darwin counterpart of the Linux netlink networkMonitor (spec §8.5).
type darwinNetMon struct {
	onChange func()
	fd       int
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// newNetworkMonitor opens an AF_ROUTE socket and starts a reader + debouncer
// goroutine. On failure it logs and returns a no-op monitor (without error),
// mirroring the Linux fallback to WireGuard-handshake polling — slower but
// still correct.
func newNetworkMonitor(onChange func()) netEvents {
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)
	if err != nil {
		log.Printf("Network monitor: AF_ROUTE socket failed: %v", err)
		return noopEvents{}
	}

	m := &darwinNetMon{
		onChange: onChange,
		fd:       fd,
		stop:     make(chan struct{}),
	}

	// Route edits we make ourselves carry our own pid; dispatchRouteBuf
	// filters them out (spec §8.5) so our split-default churn does not
	// trigger a reconnect feedback loop.
	ownPID := os.Getpid()

	// Debounce channel: a single network transition produces several
	// PF_ROUTE messages (RTM_IFINFO + RTM_NEWADDR + route edits); collapse
	// the burst into one onChange within the debounce window.
	trigger := make(chan struct{}, 1)

	m.wg.Add(2)

	// Reader goroutine: block in Read until the kernel delivers a routing
	// message, then let dispatchRouteBuf (Task 4) decide whether it is a
	// real external change worth kicking the debouncer. Stop() closes fd,
	// which unblocks Read with an error and ends the loop.
	go func() {
		defer m.wg.Done()
		buf := make([]byte, 2048)
		for {
			n, err := unix.Read(fd, buf)
			if err != nil {
				if err == unix.EINTR {
					continue
				}
				// fd closed by Stop, or an unrecoverable read error:
				// exit cleanly (daemon falls back to polling).
				return
			}
			if n <= 0 {
				select {
				case <-m.stop:
					return
				default:
					continue
				}
			}
			dispatchRouteBuf(buf[:n], ownPID, func() { m.kick(trigger) })
		}
	}()

	// Debouncer goroutine: on the first trigger wait 500ms for more, then
	// fire onChange once (same pattern as the Linux monitor).
	go func() {
		defer m.wg.Done()
		const debounce = 500 * time.Millisecond
		for {
			select {
			case <-trigger:
				timer := time.NewTimer(debounce)
			drain:
				for {
					select {
					case <-trigger:
						if !timer.Stop() {
							<-timer.C
						}
						timer.Reset(debounce)
					case <-timer.C:
						break drain
					case <-m.stop:
						timer.Stop()
						return
					}
				}
				if onChange != nil {
					onChange()
				}
			case <-m.stop:
				return
			}
		}
	}()

	log.Printf("Network monitor: watching PF_ROUTE events")
	return m
}

// kick pushes a non-blocking signal into the debounce channel.
func (m *darwinNetMon) kick(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Stop shuts the monitor down and blocks until both goroutines exit. It
// closes the stop channel (ends the debouncer) and the socket (unblocks the
// reader's Read). Safe on a nil monitor and safe to call more than once.
func (m *darwinNetMon) Stop() {
	if m == nil {
		return
	}
	m.stopOnce.Do(func() {
		close(m.stop)
		_ = unix.Close(m.fd)
	})
	m.wg.Wait()
}

// darwinSleepMon detects resume-from-sleep without cgo by comparing the wall
// clock against the monotonic clock on a 5s ticker. While the machine is
// asleep the process is frozen: the monotonic clock pauses but the wall clock
// keeps advancing, so a gap larger than wakeThreshold between two ticks means
// the system slept and just resumed (spec §8.5).
type darwinSleepMon struct {
	onWake   func()
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// newSleepMonitor starts the clock-jump ticker. It never fails, so it always
// returns a live monitor.
func newSleepMonitor(onWake func()) netEvents {
	m := &darwinSleepMon{
		onWake: onWake,
		stop:   make(chan struct{}),
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		const interval = 5 * time.Second
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		// Two baselines captured from the same instant: prevWall is read
		// via the wall clock (monotonic reading stripped with Round(0)),
		// prevMono keeps its monotonic reading so Sub uses the monotonic
		// clock alone.
		prevWall := time.Now()
		prevMono := time.Now()
		for {
			select {
			case <-ticker.C:
				now := time.Now()
				wallDelta := now.Round(0).Sub(prevWall.Round(0))
				monoDelta := now.Sub(prevMono)
				if wakeGapExceeded(wallDelta, monoDelta, wakeThreshold) {
					log.Printf("Sleep monitor: clock jump of %v (wall %v vs mono %v) — system resumed, triggering reconnect check",
						wallDelta-monoDelta, wallDelta, monoDelta)
					if m.onWake != nil {
						m.onWake()
					}
				}
				prevWall = now
				prevMono = now
			case <-m.stop:
				return
			}
		}
	}()

	log.Printf("Sleep monitor: watching for wake (clock-jump detection)")
	return m
}

// Stop ends the ticker goroutine and waits for it to exit. Safe on a nil
// monitor and safe to call more than once.
func (m *darwinSleepMon) Stop() {
	if m == nil {
		return
	}
	m.stopOnce.Do(func() {
		close(m.stop)
	})
	m.wg.Wait()
}
