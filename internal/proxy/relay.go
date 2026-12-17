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
	wg        sync.WaitGroup  // accept-loop + udp-serve + udp sweeper/readers; NOT per-conn handleTCP
	closeOnce sync.Once

	// natMu guards the per-generation UDP NAT table. It is a NEW mutex, distinct
	// from Relay.mu: generation goroutines never touch Relay.mu, so the drain of
	// an old generation can never deadlock against the lifecycle lock.
	natMu sync.Mutex
	nat   map[string]*udpFlow // keyed by inbound peer addr String(); initialised by serveUDP
}

// udpFlow is one peer's UDP relay state: a host-side socket to the local app and
// the last time this flow saw traffic (for idle eviction). Fields are guarded by
// the owning generation's natMu, except host's I/O methods which are concurrent.
type udpFlow struct {
	host net.Conn  // connected socket from hd.Dial("udp", "127.0.0.1:port")
	last time.Time // last activity (inbound datagram or host reply); under natMu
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

// serveUDP relays inbound datagrams. Each distinct remote peer that sends to the
// tunnel-side UDP port gets its own host-side socket to 127.0.0.1:<port> (the NAT
// table); replies route back to that peer and idle flows are swept. It reads from
// g.udp in a single goroutine until the listener is closed, then tears down every
// flow (closing each host socket makes its reader goroutine exit).
func (r *Relay) serveUDP(g *relayGen) {
	defer g.wg.Done()

	// Initialise the table under natMu so the natSize test accessor, which reads
	// it under natMu, is race-free regardless of ordering.
	g.natMu.Lock()
	g.nat = map[string]*udpFlow{}
	g.natMu.Unlock()

	g.wg.Add(1)
	go r.sweepUDP(g)

	buf := make([]byte, 64*1024)
	for {
		n, peer, err := g.udp.ReadFrom(buf)
		if err != nil {
			break // listener closed by closeListeners
		}
		r.handleUDP(g, peer, buf[:n])
	}

	// Listener closed: close every host socket and clear the map. Closing a
	// host socket makes its udpReader's Read error out, so the reader exits.
	g.natMu.Lock()
	for k, flow := range g.nat {
		_ = flow.host.Close()
		delete(g.nat, k)
	}
	g.natMu.Unlock()
}

// handleUDP relays one inbound datagram from peer to the local app, creating the
// peer's flow (and its reader goroutine) on first sight. Called serially from
// serveUDP's read loop. The host dial happens OUTSIDE natMu so I/O never blocks
// the sweeper or other flows.
func (r *Relay) handleUDP(g *relayGen, peer net.Addr, payload []byte) {
	key := peer.String()

	g.natMu.Lock()
	flow, ok := g.nat[key]
	g.natMu.Unlock()

	if !ok {
		host, err := r.hd.Dial("udp", fmt.Sprintf("127.0.0.1:%d", g.port))
		if err != nil {
			// UDP connect never fails for "no local listener"; a real error here
			// is unusual. Log and drop the datagram without touching status.
			r.logf("relay: udp dial 127.0.0.1:%d: %v", g.port, err)
			return
		}
		g.natMu.Lock()
		if existing, dup := g.nat[key]; dup {
			// A flow was created while we dialed unlocked; use it, drop the extra.
			g.natMu.Unlock()
			_ = host.Close()
			flow = existing
		} else {
			// peer from ReadFrom is a freshly allocated *net.UDPAddr per call, so
			// retaining it across the reader goroutine is safe.
			flow = &udpFlow{host: host, last: time.Now()}
			g.nat[key] = flow
			g.wg.Add(1)
			go r.udpReader(g, peer, flow)
			g.natMu.Unlock()
			// First datagram relayed: we are relaying. (UDP never yields
			// StatusNoLocalListener — connect can't detect a missing listener.)
			r.setStatus(StatusRelaying)
		}
	}

	g.natMu.Lock()
	flow.last = time.Now()
	g.natMu.Unlock()

	if _, err := flow.host.Write(payload); err != nil {
		r.logf("relay: udp write 127.0.0.1:%d: %v", g.port, err)
	}
}

// udpReader forwards the local app's replies on flow.host back to peer through
// the tunnel. It exits when flow.host read errors (closed by the sweeper on
// eviction or by serveUDP teardown).
func (r *Relay) udpReader(g *relayGen, peer net.Addr, flow *udpFlow) {
	defer g.wg.Done()
	buf := make([]byte, 64*1024)
	for {
		n, err := flow.host.Read(buf)
		if n > 0 {
			if _, werr := g.udp.WriteTo(buf[:n], peer); werr != nil {
				// Tunnel-side send failed. Drop this flow and close its host
				// socket so it does not linger half-dead (app sees inbound, its
				// replies go nowhere) until idle eviction; a later datagram from
				// the same peer then starts a fresh flow.
				key := peer.String()
				g.natMu.Lock()
				if g.nat[key] == flow {
					delete(g.nat, key)
				}
				g.natMu.Unlock()
				_ = flow.host.Close()
				return
			}
			g.natMu.Lock()
			flow.last = time.Now()
			g.natMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// sweepUDP evicts flows idle beyond r.udpIdle. Closing an evicted flow's host
// socket makes its reader exit and drops it from the generation's wg. Exits on
// generation cancellation.
func (r *Relay) sweepUDP(g *relayGen) {
	defer g.wg.Done()
	ticker := time.NewTicker(r.udpIdle)
	defer ticker.Stop()
	for {
		select {
		case <-g.done:
			return
		case <-ticker.C:
		}
		now := time.Now()
		g.natMu.Lock()
		for k, flow := range g.nat {
			if now.Sub(flow.last) > r.udpIdle {
				_ = flow.host.Close()
				delete(g.nat, k)
			}
		}
		g.natMu.Unlock()
	}
}

// natSize reports the current generation's UDP flow count. Test-only. It takes
// r.mu only to read the generation pointer, releases it, then takes natMu — it
// never holds both at once, so it cannot deadlock against the lifecycle lock.
func (r *Relay) natSize() int {
	r.mu.Lock()
	g := r.gen
	r.mu.Unlock()
	if g == nil {
		return 0
	}
	g.natMu.Lock()
	defer g.natMu.Unlock()
	return len(g.nat)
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
