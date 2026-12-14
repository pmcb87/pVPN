package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
)

func TestParseConnectArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    connectOpts
		wantErr bool
	}{
		{"defaults", nil, connectOpts{server: "fastest"}, false},
		{"server and protocol", []string{"US-1", "--protocol", "wireguard"}, connectOpts{server: "US-1", protocol: "wireguard"}, false},
		{"mode proxy", []string{"--mode", "proxy", "CH"}, connectOpts{server: "CH", mode: "proxy"}, false},
		{"mode tunnel", []string{"--mode", "tunnel"}, connectOpts{server: "fastest", mode: "tunnel"}, false},
		{"bogus mode", []string{"--mode", "bogus"}, connectOpts{}, true},
		{"missing mode value", []string{"--mode"}, connectOpts{}, true},
		{"profile", []string{"--profile", "US P2P"}, connectOpts{server: "fastest", profile: "US P2P"}, false},
		{"missing profile value", []string{"--profile"}, connectOpts{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseConnectArgs(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestStatusJSON(t *testing.T) {
	in := &ipc.StatusData{
		State: "Connected", Server: "US-1", ServerIP: "1.2.3.4", Country: "US",
		Protocol: "wireguard", Mode: "proxy", ProxySOCKS5: "127.0.0.1:1080",
		Duration: 90, RxBytes: 1000, TxBytes: 500,
		RxRate: 2048, TxRate: 1024, LatencyMS: 23, ExitIP: "5.6.7.8", ProxyActive: 4,
	}
	out, err := formatStatusJSON(in)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	for k, want := range map[string]any{
		"state": "Connected", "server": "US-1", "mode": "proxy",
		"rx_rate": 2048.0, "tx_rate": 1024.0, "latency_ms": 23.0,
		"exit_ip": "5.6.7.8", "proxy_active": 4.0,
		"rx_bytes": 1000.0, "tx_bytes": 500.0, "duration_sec": 90.0,
	} {
		if m[k] != want {
			t.Errorf("%s = %v, want %v", k, m[k], want)
		}
	}
	var back ipc.StatusData
	if err := json.Unmarshal([]byte(out), &back); err != nil || back != *in {
		t.Errorf("round trip mismatch: %+v (err %v)", back, err)
	}
	if !strings.Contains(out, "\n  ") {
		t.Errorf("expected indented JSON, got %q", out)
	}
}

func TestProfilesOutput(t *testing.T) {
	ns := 2
	pf := true
	cfg := &config.Config{
		Profiles: []config.ProfileConfig{{
			Name: "US P2P", Target: "country:US", Filters: []string{"p2p"},
			Mode: "proxy", Protocol: "wireguard", Netshield: &ns, PortForwarding: &pf,
		}},
		ProfileWarnings: []config.ProfileWarning{{Profile: "bad", Key: "netshield", Reason: "invalid value"}},
	}
	out := renderProfiles(cfg)
	for _, want := range []string{
		"US P2P", "country:US", "p2p", "proxy", "wireguard",
		"netshield=2", "port_forwarding=true",
		"WARNINGS", "bad", "netshield", "invalid value",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	empty := renderProfiles(&config.Config{})
	if !strings.Contains(empty, "No profiles") {
		t.Errorf("empty output = %q", empty)
	}
	if strings.Contains(empty, "WARNINGS") {
		t.Errorf("empty output should have no WARNINGS: %q", empty)
	}
}
