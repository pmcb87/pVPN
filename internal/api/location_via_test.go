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

// A 429 on a background probe (GetLocationProbe / GetLocationVia) must NOT arm
// the client-wide cooldown, or a cosmetic IP read could block the user's next
// connect. A 429 on a normal call still arms it.
func TestProbe429DoesNotArmCooldown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(APIError{Code: 2028, Error: "rate limited"})
	}))
	defer srv.Close()

	c := NewClient(nil)
	c.baseURL = srv.URL

	if _, err := c.GetLocationProbe(context.Background()); err == nil {
		t.Fatal("GetLocationProbe: want 429 error, got nil")
	}
	if d := c.RateLimitedFor(); d > 0 {
		t.Errorf("probe 429 armed cooldown (%s); it must not", d)
	}

	// A non-probe call to the same endpoint DOES arm the cooldown.
	if _, err := c.GetLocation(context.Background()); err == nil {
		t.Fatal("GetLocation: want 429 error, got nil")
	}
	if c.RateLimitedFor() <= 0 {
		t.Error("non-probe 429 did not arm the cooldown; it must")
	}
}

// A 401 on a tunnel-dialed probe triggers a token refresh, and that refresh must
// go over the default transport — never through the probe's dial override —
// since rotating the single-use token through a tearing tunnel can strand the
// session.
func TestRefreshDoesNotUseDialOverride(t *testing.T) {
	var locationHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vpn/v1/location":
			locationHits++
			if locationHits == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(APIError{Code: 401, Error: "stale token"})
				return
			}
			_ = json.NewEncoder(w).Encode(LocationResponse{Code: 1000, IP: "185.98.169.79"})
		case "/auth/refresh":
			_ = json.NewEncoder(w).Encode(RefreshResponse{AccessToken: "new-access", RefreshToken: "new-refresh"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvHost, srvPort, _ := net.SplitHostPort(srv.Listener.Addr().String())

	c := NewClient(nil)
	c.baseURL = "http://api.test.invalid:" + srvPort
	c.SetPinnedAPIIPs([]string{srvHost})
	c.accessToken = "stale-access"
	c.refreshToken = "refresh-token"
	c.uid = "uid"

	var overrideDials int
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		overrideDials++
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}

	loc, err := c.GetLocationVia(context.Background(), dial)
	if err != nil {
		t.Fatalf("GetLocationVia: %v", err)
	}
	if loc.IP != "185.98.169.79" {
		t.Errorf("IP = %q, want 185.98.169.79", loc.IP)
	}
	// Two location requests (the 401 and the post-refresh retry) go through the
	// override dialer; the /auth/refresh in between must NOT, so exactly 2.
	if overrideDials != 2 {
		t.Errorf("override dialer invoked %d times, want 2 (refresh must use the default transport)", overrideDials)
	}
	if locationHits != 2 {
		t.Errorf("location endpoint hit %d times, want 2", locationHits)
	}
}
