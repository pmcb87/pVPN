package api

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// CloseIdleConnections must drop the pooled keep-alive connection so the next
// request dials fresh. This is the primitive the daemon relies on to force the
// tunnel-mode VPN-IP probe onto a fresh connection (one that egresses through
// the tunnel) instead of reusing the physical-NIC connection opened during the
// pre-connect capture.
func TestCloseIdleConnectionsForcesRedial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewClient(nil)

	var dials int32
	base := c.transport.DialContext
	c.transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		atomic.AddInt32(&dials, 1)
		return base(ctx, network, addr)
	}

	do := func() {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	do() // first request: one dial
	do() // keep-alive reuse: no new dial
	if got := atomic.LoadInt32(&dials); got != 1 {
		t.Fatalf("expected the second request to reuse the pooled connection (1 dial), got %d", got)
	}

	c.CloseIdleConnections()

	do() // pool dropped: forced fresh dial
	if got := atomic.LoadInt32(&dials); got != 2 {
		t.Fatalf("expected a fresh dial after CloseIdleConnections (2 total), got %d", got)
	}
}

// Zero-value client (nil transport) must not panic.
func TestCloseIdleConnectionsNilTransportSafe(t *testing.T) {
	(&Client{}).CloseIdleConnections()
}
