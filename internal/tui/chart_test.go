package tui

import (
	"strings"
	"testing"
)

func TestRenderThroughput_NonEmptyAndSafe(t *testing.T) {
	out := renderThroughput([]float64{1, 2, 3, 2, 1}, []float64{0, 1, 0, 1, 0}, 20, 4)
	if strings.TrimSpace(out) == "" {
		t.Fatal("expected non-empty chart output")
	}
	_ = renderThroughput(nil, nil, 20, 4)
	_ = renderThroughput([]float64{5}, []float64{5}, 20, 4)
	if renderThroughput([]float64{1, 2}, []float64{1, 2}, 0, 0) != "" {
		t.Fatal("expected empty output for non-positive dimensions")
	}
	// h must be >= 3: h==1 and h==2 must return "" (h==2 is the former
	// "NaN"-axis path) and must not panic.
	if renderThroughput([]float64{1, 2, 3}, []float64{3, 2, 1}, 20, 1) != "" {
		t.Fatal("expected empty output for h<3 (h=1)")
	}
	if renderThroughput([]float64{1, 2, 3}, []float64{3, 2, 1}, 20, 2) != "" {
		t.Fatal("expected empty output for h<3 (h=2)")
	}
}

func TestRenderSparkline_WidthAndSafe(t *testing.T) {
	out := renderSparkline([]float64{1, 5, 2, 8, 3}, 10)
	if strings.TrimSpace(out) == "" {
		t.Fatal("expected non-empty sparkline")
	}
	_ = renderSparkline(nil, 10)
	_ = renderSparkline([]float64{3}, 10)
	if renderSparkline([]float64{1, 2, 3}, 0) != "" {
		t.Fatal("expected empty output for non-positive width")
	}
}
