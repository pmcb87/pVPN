package config

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestDefaultConfig_ProxyMode(t *testing.T) {
	cfg := DefaultConfig()

	wantMode := "tunnel"
	if runtime.GOOS == "darwin" {
		wantMode = "proxy"
	}
	if cfg.Connection.Mode != wantMode {
		t.Errorf("default mode = %q, want %q", cfg.Connection.Mode, wantMode)
	}
	if cfg.Proxy.Socks5Listen != "127.0.0.1:1080" {
		t.Errorf("default socks5_listen = %q, want %q", cfg.Proxy.Socks5Listen, "127.0.0.1:1080")
	}
	if cfg.Proxy.HTTPListen != "127.0.0.1:3128" {
		t.Errorf("default http_listen = %q, want %q", cfg.Proxy.HTTPListen, "127.0.0.1:3128")
	}
}

func TestProxyConfig_SaveAndLoadRoundTrip(t *testing.T) {
	setTestPaths(t)

	cfg := DefaultConfig()
	cfg.Connection.Mode = "proxy"
	cfg.Proxy.Socks5Listen = "127.0.0.1:9050"
	cfg.Proxy.HTTPListen = "127.0.0.1:8118"

	if err := cfg.Save(); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if loaded.Connection.Mode != "proxy" {
		t.Errorf("mode = %q, want %q", loaded.Connection.Mode, "proxy")
	}
	if loaded.Proxy.Socks5Listen != "127.0.0.1:9050" {
		t.Errorf("socks5_listen = %q, want %q", loaded.Proxy.Socks5Listen, "127.0.0.1:9050")
	}
	if loaded.Proxy.HTTPListen != "127.0.0.1:8118" {
		t.Errorf("http_listen = %q, want %q", loaded.Proxy.HTTPListen, "127.0.0.1:8118")
	}
}

func TestLoad_ProxyOverridesDefaults(t *testing.T) {
	setTestPaths(t)
	if err := EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs() error: %v", err)
	}

	blob := `[connection]
mode = "proxy"

[proxy]
socks5_listen = "127.0.0.1:2080"
http_listen = ""
`
	if err := os.WriteFile(ConfigFile(), []byte(blob), 0600); err != nil {
		t.Fatalf("WriteFile error: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.Connection.Mode != "proxy" {
		t.Errorf("mode = %q, want %q", cfg.Connection.Mode, "proxy")
	}
	if cfg.Proxy.Socks5Listen != "127.0.0.1:2080" {
		t.Errorf("socks5_listen = %q, want %q", cfg.Proxy.Socks5Listen, "127.0.0.1:2080")
	}
	if cfg.Proxy.HTTPListen != "" {
		t.Errorf("http_listen = %q, want empty (disabled)", cfg.Proxy.HTTPListen)
	}
}

func TestLoad_OmittedProxyKeysKeepDefaults(t *testing.T) {
	setTestPaths(t)
	if err := EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs() error: %v", err)
	}

	blob := `[connection]
protocol = "stealth"
`
	if err := os.WriteFile(ConfigFile(), []byte(blob), 0600); err != nil {
		t.Fatalf("WriteFile error: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	wantMode := "tunnel"
	if runtime.GOOS == "darwin" {
		wantMode = "proxy"
	}
	if cfg.Connection.Mode != wantMode {
		t.Errorf("mode = %q, want default %q", cfg.Connection.Mode, wantMode)
	}
	if cfg.Proxy.Socks5Listen != "127.0.0.1:1080" {
		t.Errorf("socks5_listen = %q, want default", cfg.Proxy.Socks5Listen)
	}
	if cfg.Proxy.HTTPListen != "127.0.0.1:3128" {
		t.Errorf("http_listen = %q, want default", cfg.Proxy.HTTPListen)
	}
}

func TestProxyConfigValidate(t *testing.T) {
	err := ProxyConfig{}.Validate()
	if err == nil {
		t.Fatal("expected error for empty socks5_listen")
	}
	if !strings.Contains(err.Error(), "proxy.socks5_listen") {
		t.Errorf("error %q does not mention proxy.socks5_listen", err)
	}

	if err := (ProxyConfig{Socks5Listen: "127.0.0.1:1080"}).Validate(); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	// HTTP disabled is valid.
	if err := (ProxyConfig{Socks5Listen: "127.0.0.1:1080", HTTPListen: ""}).Validate(); err != nil {
		t.Errorf("unexpected error with HTTP disabled: %v", err)
	}
}
