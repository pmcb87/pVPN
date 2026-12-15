// Package tui chart.go is the ONLY file in this codebase that imports the
// ntcharts charting library. The rest of the TUI renders throughput and
// latency visuals exclusively through renderThroughput and renderSparkline,
// so swapping or upgrading the charting backend touches only this file.
package tui

import (
	"time"

	"github.com/NimbleMarkets/ntcharts/linechart/timeserieslinechart"
	"github.com/NimbleMarkets/ntcharts/sparkline"
)

// chartEpoch is an arbitrary fixed base time used to space successive samples
// one second apart along the time axis. The absolute instant is irrelevant;
// only the relative spacing between samples matters for rendering.
var chartEpoch = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

// renderThroughput renders a dual-series (download, upload) braille line chart
// sized w columns by h rows. down and up are plotted as two data sets sharing
// the same per-sample time axis (one second between samples). It returns the
// empty string when w<=0 or h<2, and is safe on nil or single-sample input.
//
// h must be >= 2: timeserieslinechart reserves one row for the axis, so h==1
// leaves zero graph rows and the braille renderer panics. If down and up differ
// in length they are aligned by index (no length enforcement here -- keeping the
// two series the same length is the caller's job).
func renderThroughput(down, up []float64, w, h int) string {
	if w <= 0 || h < 2 {
		return ""
	}

	lc := timeserieslinechart.New(w, h)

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
