package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// GetLocationVia must route the request through the supplied dialer, and that
// dialer must receive the client's *pinned* ip:port (rewrite applied), not the
// original hostname. The response IP must round-trip.
func TestGetLocationViaUsesDialerAndPinning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(LocationResponse{Code: 1000, IP: "185.98.169.79"})
	}))
	defer srv.Close()
	srvHost, srvPort, _ := net.SplitHostPort(srv.Listener.Addr().String())

	c := NewClient(nil)
	// Point the API host's pinned IP at the test server and make baseURL use
	// that host. SetPinnedAPIIPs pins hostFromURL(c.baseURL), so baseURL must
	// be set first; it pins host "api.test.invalid" -> srvHost.
	c.baseURL = "http://api.test.invalid:" + srvPort
	c.SetPinnedAPIIPs([]string{srvHost})

	var gotAddr string
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		gotAddr = addr // must be the pinned ip:port
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}

	loc, err := c.GetLocationVia(context.Background(), dial)
	if err != nil {
		t.Fatalf("GetLocationVia: %v", err)
	}
	if loc.IP != "185.98.169.79" {
		t.Errorf("IP = %q, want 185.98.169.79", loc.IP)
	}
	wantAddr := net.JoinHostPort(srvHost, srvPort)
	if gotAddr != wantAddr {
		t.Errorf("dialer saw %q, want pinned %q", gotAddr, wantAddr)
	}
}

// GetLocation (default transport) must still work unchanged.
func TestGetLocationDefaultTransportUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(LocationResponse{Code: 1000, IP: "203.0.113.5"})
	}))
	defer srv.Close()

	c := NewClient(nil)
	c.baseURL = srv.URL
	loc, err := c.GetLocation(context.Background())
	if err != nil || loc.IP != "203.0.113.5" {
		t.Fatalf("GetLocation = %+v, err=%v", loc, err)
	}
}
