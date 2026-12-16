package tui

import "testing"

func TestContentHeightReservesNavAndFooter(t *testing.T) {
	a := App{height: 40}
	if got, want := a.contentHeight(), 40-navHeight-footerHeight; got != want {
		t.Fatalf("contentHeight=%d want %d", got, want)
	}
}
