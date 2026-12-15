package daemon

import "testing"

func TestResolveMode(t *testing.T) {
	tests := []struct {
		param, cfg, want string
	}{
		{"", "tunnel", "tunnel"},
		{"proxy", "tunnel", "proxy"},
		{"tunnel", "proxy", "tunnel"},
		{"", "", ""},
	}
	for _, tt := range tests {
		if got := resolveMode(tt.param, tt.cfg); got != tt.want {
			t.Errorf("resolveMode(%q, %q) = %q, want %q", tt.param, tt.cfg, got, tt.want)
		}
	}
}
