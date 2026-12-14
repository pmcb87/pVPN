package daemon

import (
	"testing"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
)

// Stop() can run before Run() assigns the real monitors (signal during early
// startup), so New must leave them non-nil no-ops rather than nil interfaces.
func TestNewMonitorsNeverNil_StopBeforeRunIsSafe(t *testing.T) {
	d := New(&config.Config{}, api.NewClient(nil), nil)
	if d.netMon == nil || d.sleepMon == nil {
		t.Fatalf("monitors must be non-nil after New: netMon=%v sleepMon=%v", d.netMon, d.sleepMon)
	}
	d.Stop() // must not panic
}
