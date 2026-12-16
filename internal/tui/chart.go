// Package tui chart.go is the ONLY file in this codebase that imports the
// ntcharts charting library. The rest of the TUI renders throughput and
// latency visuals exclusively through renderThroughput and renderSparkline,
// so swapping or upgrading the charting backend touches only this file.
package tui

import (
	"fmt"
	"time"

	"github.com/NimbleMarkets/ntcharts/linechart/timeserieslinechart"
	"github.com/NimbleMarkets/ntcharts/sparkline"
)

// chartEpoch is an arbitrary fixed base time used to space successive samples
// one second apart along the time axis. The absolute instant is irrelevant;
// only the relative spacing between samples matters for rendering.
var chartEpoch = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

// rateAxisLabel formats a bytes/sec Y-axis tick compactly (e.g. "6M", "512K").
// The chart's absolute time spacing is meaningless to the viewer, so the X axis
// is suppressed entirely; only this rate scale on the Y axis is shown.
func rateAxisLabel(_ int, v float64) string {
	switch {
	case v >= 1<<30:
		return fmt.Sprintf("%.0fG", v/float64(1<<30))
	case v >= 1<<20:
		return fmt.Sprintf("%.0fM", v/float64(1<<20))
	case v >= 1<<10:
		return fmt.Sprintf("%.0fK", v/float64(1<<10))
	default:
		return fmt.Sprintf("%.0f", v)
	}
}

// renderThroughput renders a dual-series (download, upload) braille line chart
// sized w columns by h rows. down and up are plotted as two data sets sharing
// the same per-sample time axis (one second between samples). It returns the
// empty string when w<=0 or h<3, and is safe on nil or single-sample input.
//
// h must be >= 3: the braille graph needs at least two plot rows, and at h==2
// timeserieslinechart emits a literal "NaN" Y-axis label instead of a usable
// scale. The dated X axis is suppressed (WithXYSteps x=0) because absolute
// sample times are meaningless here; the Y axis auto-scales to the real peak
// rate and is labeled compactly via rateAxisLabel. If down and up differ in
// length they are aligned by index (no length enforcement here -- keeping the
// two series the same length is the caller's job).
func renderThroughput(down, up []float64, w, h int) string {
	if w <= 0 || h < 3 {
		return ""
	}

	// Pin the X time range to exactly span the pushed samples so the series
	// fill the graph width. Without this the default [now, now+1s] window (the
	// chartEpoch samples fall far outside it) collapses every point into the
	// first column instead of drawing a band across the panel.
	n := len(down)
	if len(up) > n {
		n = len(up)
	}
	span := n - 1
	if span < 1 {
		span = 1
	}

	lc := timeserieslinechart.New(w, h,
		timeserieslinechart.WithXYSteps(0, 2), // x=0 drops the meaningless dated X axis; keep the Y rate scale
		timeserieslinechart.WithYLabelFormatter(rateAxisLabel),
		timeserieslinechart.WithTimeRange(chartEpoch, chartEpoch.Add(time.Duration(span)*time.Second)),
	)

	push := func(name string, vals []float64) {
		for i, v := range vals {
			lc.PushDataSet(name, timeserieslinechart.TimePoint{
				Time:  chartEpoch.Add(time.Duration(i) * time.Second),
				Value: v,
			})
		}
	}
	push("download", down)
	push("upload", up)

	lc.DrawBrailleAll()
	return lc.View()
}

// renderSparkline renders a single-series block-based (e.g. ▁▂▃) sparkline of
// width w and height 1. It returns the empty string when w<=0 or len(vals)==0,
// and is safe on single-sample input.
func renderSparkline(vals []float64, w int) string {
	if w <= 0 || len(vals) == 0 {
		return ""
	}

	sl := sparkline.New(w, 1)
	sl.PushAll(vals)
	sl.Draw()
	return sl.View()
}
