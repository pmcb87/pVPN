package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
)

const (
	keySOCKS5 = "proxy.socks5_listen"
	keyHTTP   = "proxy.http_listen"
)

// Config selects where the local proxy listeners bind. Both addresses must be
// loopback so the proxy is never reachable from the network.
type Config struct {
	SOCKS5Listen string // e.g. "127.0.0.1:1080"; required
	HTTPListen   string // e.g. "127.0.0.1:3128"; "" disables the HTTP proxy
}

// Server owns the loopback listeners for one proxy session. It stays bound
// across tunnel reconnects (the DialerProvider returns nil meanwhile, so
// requests fail cleanly); Close is the full teardown.
type Server struct {
	socks, http net.Listener
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	onLog       func(string)
	active      atomic.Int64 // in-flight proxied connections

	closeOnce sync.Once
	closeErr  error
}

// New validates cfg, binds the listeners and starts accepting. On any failure
// it returns an error and leaves nothing bound.
func New(cfg Config, dp DialerProvider, onLog func(string)) (*Server, error) {
	if cfg.SOCKS5Listen == "" {
		return nil, fmt.Errorf("%s is required", keySOCKS5)
	}
	if err := requireLoopback(keySOCKS5, cfg.SOCKS5Listen); err != nil {
		return nil, err
	}
	if cfg.HTTPListen != "" {
		if err := requireLoopback(keyHTTP, cfg.HTTPListen); err != nil {
			return nil, err
		}
	}

	socks, err := bind(keySOCKS5, cfg.SOCKS5Listen)
	if err != nil {
		return nil, err
	}
	var httpLn net.Listener
	if cfg.HTTPListen != "" {
		httpLn, err = bind(keyHTTP, cfg.HTTPListen)
		if err != nil {
			_ = socks.Close()
			return nil, err
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{socks: socks, http: httpLn, ctx: ctx, cancel: cancel, onLog: onLog}
	s.serve(socks, "socks5", dp, ServeSOCKS5Conn)
	if httpLn != nil {
		s.serve(httpLn, "http", dp, ServeHTTPConn)
	}
	return s, nil
}

// Addrs returns the actually-bound addresses; http is "" when disabled.
func (s *Server) Addrs() (socks5, http string) {
	socks5 = s.socks.Addr().String()
	if s.http != nil {
		http = s.http.Addr().String()
	}
	return socks5, http
}

// ActiveConns returns the number of proxied connections currently in flight.
func (s *Server) ActiveConns() int { return int(s.active.Load()) }

// Close stops accepting, closes the listeners and cancels in-flight
// connections. It is safe to call more than once.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.closeErr = s.socks.Close()
		if s.http != nil {
			if err := s.http.Close(); err != nil && s.closeErr == nil {
				s.closeErr = err
			}
		}
		s.wg.Wait()
	})
	return s.closeErr
}

type connHandler func(ctx context.Context, c net.Conn, dp DialerProvider) error

func (s *Server) serve(ln net.Listener, name string, dp DialerProvider, h connHandler) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				if s.ctx.Err() == nil {
					s.logf("%s proxy: accept failed, listener stopped: %v", name, err)
				}
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.active.Add(1)
				defer s.active.Add(-1)
				_ = h(s.ctx, conn, dp)
			}()
		}
	}()
}

func (s *Server) logf(format string, args ...any) {
	if s.onLog != nil {
		s.onLog(fmt.Sprintf(format, args...))
	}
}

// bind listens on addr, translating an address-in-use failure into the
// user-facing message that names the config key.
func bind(key, addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return nil, fmt.Errorf("%s is already in use (%s)", addr, key)
		}
		return nil, fmt.Errorf("bind %s (%s): %w", addr, key, err)
	}
	return ln, nil
}

// requireLoopback rejects any listen address whose host is not loopback. A
// hostname must resolve exclusively to loopback addresses.
func requireLoopback(key, addr string) error {
	bad := fmt.Errorf("%s must be a loopback address: %q", key, addr)
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return bad
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return bad
		}
		return nil
	}
	ips, err := net.LookupHost(host)
	if err != nil || len(ips) == 0 {
		return bad
	}
	for _, s := range ips {
		ip := net.ParseIP(s)
		if ip == nil || !ip.IsLoopback() {
			return bad
		}
	}
	return nil
}
