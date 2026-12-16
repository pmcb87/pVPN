package tui

import (
	"strings"

	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/charmbracelet/x/ansi"
)

type footerContext struct {
	view        View
	statusState string // StatusModel state when view == ViewStatus
	daemonMode  bool
}

// footerHintKeys returns the i18n keys for the context, in display order.
// Pure and language-independent so it is unit-tested directly.
func footerHintKeys(ctx footerContext) []string {
	var keys []string
	if ctx.daemonMode {
		keys = append(keys, "footer.close_ui")
	} else {
		keys = append(keys, "footer.quit_standalone")
	}
	if ctx.view == ViewStatus {
		switch ctx.statusState {
		case "connected":
			keys = append(keys, "footer.disconnect", "footer.refresh")
		case "error", "disconnected":
			keys = append(keys, "footer.back")
		case "reconnecting":
			keys = append(keys, "footer.disconnect")
		}
	}
	if !ctx.daemonMode {
		keys = append(keys, "footer.standalone_note")
	}
	return keys
}

func renderFooter(w int, ctx footerContext) string {
	if w <= 0 {
		return ""
	}
	keys := footerHintKeys(ctx)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = i18n.T(k)
	}
	line := strings.Join(parts, " · ")
	line = ansi.Truncate(line, w, "")
	return StyleHelp.Render(line)
}
