package tui

import (
	"slices"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func TestFooterHintKeys(t *testing.T) {
	cases := []struct {
		name string
		ctx  footerContext
		want []string
	}{
		{"connected daemon", footerContext{view: ViewStatus, statusState: "connected", daemonMode: true},
			[]string{"footer.close_ui", "footer.disconnect", "footer.refresh"}},
		{"error daemon", footerContext{view: ViewStatus, statusState: "error", daemonMode: true},
			[]string{"footer.close_ui", "footer.back"}},
		{"reconnecting daemon", footerContext{view: ViewStatus, statusState: "reconnecting", daemonMode: true},
			[]string{"footer.close_ui", "footer.disconnect"}},
		{"servers daemon", footerContext{view: ViewServers, daemonMode: true},
			[]string{"footer.close_ui"}},
		{"connected standalone", footerContext{view: ViewStatus, statusState: "connected", daemonMode: false},
			[]string{"footer.quit_standalone", "footer.disconnect", "footer.refresh", "footer.standalone_note"}},
	}
	for _, c := range cases {
		if got := footerHintKeys(c.ctx); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestRenderFooter_TruncatesToWidth(t *testing.T) {
	out := renderFooter(10, footerContext{view: ViewStatus, statusState: "connected", daemonMode: true})
	if w := lipgloss.Width(out); w > 10 {
		t.Fatalf("footer width %d > 10", w)
	}
}
