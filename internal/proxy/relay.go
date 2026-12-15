package proxy

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"
)

// NetListener opens listeners INSIDE the tunnel. In production the gVisor
// netstack supplies the implementation (internal/vpn); tests supply a fake
// backed by real loopback sockets.
type NetListener interface {
	ListenTCP(port uint16) (net.Listener, error)
	ListenUDP(port uint16) (net.PacketConn, error)
}

// HostDialer dials the user's local app on the real OS network (loopback).
// Injectable so tests can point the relay at an echo server.
type HostDialer interface {
	Dial(network, address string) (net.Conn, error)
}

// HostDialerFunc adapts a plain function to HostDialer.
type HostDialerFunc func(network, address string) (net.Conn, error)

// Dial implements HostDialer.
func (f HostDialerFunc) Dial(network, address string) (net.Conn, error) { return f(network, address) }

// Relay local-status constants.
const (
	StatusIdle            = ""                  // not relaying (port 0 / stopped)
	StatusRelaying        = "relaying"          // listening; last local dial OK (or none yet)
	StatusNoLocalListener = "no-local-listener" // inbound arrived but nothing on 127.0.0.1:P
)

// relayGen is one generation of the relay: the listeners bound for a single
// forwarded port plus the goroutines serving them. Its goroutines MUST NEVER
// acquire Relay.mu — they use the status mutex only — so the wg.Wait that
// drains an old generation can never deadlock against the lifecycle lock.
type relayGen struct {
	port      uint16
	tcp       net.Listener
	udp       net.PacketConn
	cancel    context.CancelFunc
	done      <-chan struct{} // ctx.Done()
	wg        sync.WaitGroup  // accept-loop + udp-serve (+ Task 4 sweeper/readers); NOT per-conn handleTCP
	closeOnce sync.Once
}

// closeListeners releases the bound port immediately (even before the serving
// goroutines have exited) and signals them to stop. Idempotent.
func (g *relayGen) closeListeners() {
	g.closeOnce.Do(func() {
		g.cancel()
		if g.tcp != nil {
			_ = g.tcp.Close()
		}
		if g.udp != nil {
			_ = g.udp.Close()
		}
	})
}

// Relay listens inside the tunnel on a forwarded port and relays each inbound
// connection to the user's local app on 127.0.0.1:<port>. TCP is relayed now;
// UDP is a stub for the next task (it binds the port but relays nothing yet).
//
// Lifecycle: mu serializes Retarget/Stop and guards gen/port/stopped. Each
// generation's goroutines never take mu, so transitions are race-free and the
// drain of an old generation happens outside the lock without deadlock.
type Relay struct {
	nl      NetListener
	hd      HostDialer
	onLog   func(string)
	udpIdle time.Duration // idle timeout for UDP flows; set here, used by Task 4

	mu      sync.Mutex
	gen     *relayGen
	port    uint16
	stopped bool

	statusMu sync.Mutex
	status   string
}

// NewRelay builds a relay that opens tunnel-side listeners via nl and dials the
// local app via hd. onLog, when non-nil, receives human-readable log lines.
func NewRelay(nl NetListener, hd HostDialer, onLog func(string)) *Relay {
	return &Relay{
		nl:      nl,
		hd:      hd,
		onLog:   onLog,
		udpIdle: 60 * time.Second,
		status:  StatusIdle,
	}
}

// Retarget moves the relay to listen on port (0 stops it). It is a no-op when
// already on that port or after Stop. On a failed start it leaves the relay
// stopped and returns the error.
func (r *Relay) Retarget(port uint16) error {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil
	}
	if port == r.port {
		// No-op: same port (keep the existing listeners) or already at 0.
		r.mu.Unlock()
		return nil
	}

	old := r.gen
	if old != nil {
		old.closeListeners() // release the old port now, before its goroutines exit
	}

	if port != 0 {
		newGen, err := r.startGen(port)
		if err != nil {
			r.gen = nil
			r.port = 0
			r.mu.Unlock()
			if old != nil {
				old.wg.Wait()
			}
			r.setStatus(StatusIdle)
			return err
		}
		r.gen = newGen
		r.port = port
	} else {
		r.gen = nil
		r.port = 0
	}
	// newGen is installed under the lock, so a concurrent Retarget sees the
	// current state; there is no generation-overwrite race.
	r.mu.Unlock()

	if old != nil {
		old.wg.Wait() // drain the OLD generation outside the lock (it never takes mu)
	}

	if port != 0 {
		r.setStatus(StatusRelaying)
	} else {
		r.setStatus(StatusIdle)
	}
	return nil
}

// Stop permanently stops the relay and drains its goroutines. Idempotent; after
// Stop, Retarget is a no-op.
func (r *Relay) Stop() {
	r.mu.Lock()
	r.stopped = true
	old := r.gen
	r.gen = nil
	r.port = 0
	if old != nil {
		old.closeListeners()
	}
	r.mu.Unlock()

	if old != nil {
		old.wg.Wait()
	}
	r.setStatus(StatusIdle)
}

// LocalStatus returns the current status constant.
func (r *Relay) LocalStatus() string {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	return r.status
}

// startGen binds TCP+UDP on port and starts the serving goroutines. The caller
// holds r.mu. The old generation's listeners are already closed, so binding the
// same port succeeds.
func (r *Relay) startGen(port uint16) (*relayGen, error) {
	tcp, err := r.nl.ListenTCP(port)
	if err != nil {
		return nil, err
	}
	udp, err := r.nl.ListenUDP(port)
	if err != nil {
		_ = tcp.Close()
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	g := &relayGen{
		port:   port,
		tcp:    tcp,
		udp:    udp,
		cancel: cancel,
		done:   ctx.Done(),
	}
	g.wg.Add(1)
	go r.serveTCP(g)
	g.wg.Add(1)
	go r.serveUDP(g)
	return g, nil
}

// serveTCP accepts inbound tunnel connections until the listener is closed.
func (r *Relay) serveTCP(g *relayGen) {
	defer g.wg.Done()
	for {
		c, err := g.tcp.Accept()
		if err != nil {
			return // listener closed by closeListeners
		}
		go r.handleTCP(g, c)
	}
}

// serveUDP is a Task-4 stub. It holds the UDP port bound until the generation
// is cancelled, but relays nothing yet. Task 4 replaces this body with the
// datagram relay (per-flow NAT table keyed by the inbound remote address,
// swept on r.udpIdle).
func (r *Relay) serveUDP(g *relayGen) {
	defer g.wg.Done()
	<-g.done
}

// handleTCP relays one inbound connection to the local app. It is deliberately
// NOT tracked by g.wg: it is per-connection, bounded, and drained by closing
// both conns (relay closes both on return), so it never blocks Retarget/Stop.
func (r *Relay) handleTCP(g *relayGen, inbound net.Conn) {
	host, err := r.hd.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", g.port))
	if err != nil {
		r.setStatus(StatusNoLocalListener)
		r.logf("relay: no local listener on 127.0.0.1:%d: %v", g.port, err)
		_ = inbound.Close()
		return
	}
	r.setStatus(StatusRelaying)
	// relay copies both ways and closes both conns before returning.
	relay(inbound, host)
}

func (r *Relay) setStatus(s string) {
	r.statusMu.Lock()
	r.status = s
	r.statusMu.Unlock()
}

func (r *Relay) logf(format string, args ...any) {
	if r.onLog != nil {
		r.onLog(fmt.Sprintf(format, args...))
	}
}
