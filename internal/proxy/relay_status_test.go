package proxy

import "testing"

// TestRelayStatusConstantsAreStableWireValues pins the string VALUES of the
// relay status constants. These values are a de-facto contract: the daemon
// ships PortForwardLocalStatus() over IPC (ipc.StatusData.PortForwardLocal),
// and the CLI (cmd/pvpnctl) and TUI (internal/tui) switch on these exact
// string literals to render the "relaying" / "nothing listening" hint. Those
// consumers do not import this package, so changing a value here would leave
// the build and every other test green while silently breaking the UI hint.
// This test makes such a rename fail loudly instead.
func TestRelayStatusConstantsAreStableWireValues(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"StatusIdle", StatusIdle, ""},
		{"StatusRelaying", StatusRelaying, "relaying"},
		{"StatusNoLocalListener", StatusNoLocalListener, "no-local-listener"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q (CLI/TUI and IPC switch on this literal; update them before changing it)", c.name, c.got, c.want)
		}
	}
}
