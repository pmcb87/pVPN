package main

import "testing"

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
