// Package tui chart.go is the ONLY file in this codebase that renders the
// throughput and latency visuals. The throughput graph is a custom mirrored
// braille "area" renderer (btop-style); the latency sparkline is a braille
// sparkline tinted per column with a green→orange→red heat gradient (low latency
// is good/green, high is bad/red). The rest of the TUI draws these exclusively
// through renderThroughput and renderSparkline, so swapping or upgrading either
// backend touches only this file.
package tui

import (
	"fmt"
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Throughput gradient endpoints match the ↓/↑ header labels: download is teal
// (ColorAccent) and upload is purple (ColorSecondary). Each filled area
// brightens from the centre line toward its outer edge (its peak).
const (
	throughputDownHex = "#00F0C8" // ColorAccent
	throughputUpHex   = "#8B6FFF" // ColorSecondary
)

// rateAxisLabel formats a bytes/sec scale label compactly (e.g. "6M", "512K").
func rateAxisLabel(v float64) string {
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

// renderThroughput draws a mirrored, filled braille "area" graph of download
// and upload over time, btop-style: download fills upward from a centre line,
// upload fills downward, each auto-scaled to its own peak so both stay visible
// even when one dwarfs the other (the numeric rates live in the header above).
// The fill is coloured with a vertical gradient, brightest at each series'
// peak. A small left gutter shows each series' peak value (download at the top
// row, upload at the bottom). w is the total width in cells (gutter included),
// h the height in rows. Newest samples are on the right. Returns "" when w<=0
// or h<3, and is safe on nil or single-sample input.
//
// h must be >= 3 so each half gets at least one row; the dashboard falls back to
// a compact card below that.
func renderThroughput(down, up []float64, w, h int) string {
	if w <= 0 || h < 3 {
		return ""
	}

	n := len(down)
	if len(up) > n {
		n = len(up)
	}
	downMax := seriesMax(down)
	upMax := seriesMax(up)

	// Left axis gutter: download peak on the top row, upload peak on the bottom
	// row (btop-style corner scale). Dropped if it would crowd out the graph.
	downLabel := rateAxisLabel(downMax)
	upLabel := rateAxisLabel(upMax)
	gutterW := len(downLabel)
	if len(upLabel) > gutterW {
		gutterW = len(upLabel)
	}
	brailleCols := w - gutterW - 1
	showGutter := brailleCols >= 8
	if !showGutter {
		gutterW = 0
		brailleCols = w
	}
	if brailleCols < 1 {
		brailleCols = 1
	}

	// Split rows into a download half (top, grows up from the centre) and an
	// upload half (bottom, grows down). The centre falls on a cell-row boundary,
	// so every row belongs wholly to one series and can take a single colour.
	downRows := (h + 1) / 2
	upRows := h - downRows
	downSub := downRows * 4
	upSub := upRows * 4
	totalSub := h * 4
	subCols := brailleCols * 2

	// filled[subRow][subCol] marks a lit braille dot; subRow 0 is the top.
	filled := make([][]bool, totalSub)
	for i := range filled {
		filled[i] = make([]bool, subCols)
	}

	for sx := 0; sx < subCols; sx++ {
		idx := sampleIndex(sx, subCols, n)
		dv, uv := 0.0, 0.0
		if idx >= 0 {
			if idx < len(down) {
				dv = down[idx]
			}
			if idx < len(up) {
				uv = up[idx]
			}
		}
		if downMax > 0 && downSub > 0 { // fill up from the centre
			fh := clampInt(int(math.Round(dv/downMax*float64(downSub))), 0, downSub)
			for k := 0; k < fh; k++ {
				filled[downSub-1-k][sx] = true
			}
		}
		if upMax > 0 && upSub > 0 { // fill down from the centre
			fh := clampInt(int(math.Round(uv/upMax*float64(upSub))), 0, upSub)
			for k := 0; k < fh; k++ {
				filled[downSub+k][sx] = true
			}
		}
	}

	// Braille dot bit per (column-in-cell, row-in-cell): left column rows 0..3
	// are 0x01,0x02,0x04,0x40; right column 0x08,0x10,0x20,0x80.
	leftBits := [4]byte{0x01, 0x02, 0x04, 0x40}
	rightBits := [4]byte{0x08, 0x10, 0x20, 0x80}

	var b strings.Builder
	for r := 0; r < h; r++ {
		var rowColor lipgloss.Color
		if r < downRows { // download: brighten toward the top
			t := 1.0
			if downRows > 1 {
				t = float64(downRows-1-r) / float64(downRows-1)
			}
			rowColor = shade(throughputDownHex, t)
		} else { // upload: brighten toward the bottom
			lr := r - downRows
			t := 1.0
			if upRows > 1 {
				t = float64(lr) / float64(upRows-1)
			}
			rowColor = shade(throughputUpHex, t)
		}
		style := lipgloss.NewStyle().Foreground(rowColor)

		var cells strings.Builder
		for c := 0; c < brailleCols; c++ {
			var bits byte
			for dy := 0; dy < 4; dy++ {
				sr := r*4 + dy
				if filled[sr][c*2] {
					bits |= leftBits[dy]
				}
				if filled[sr][c*2+1] {
					bits |= rightBits[dy]
				}
			}
			cells.WriteRune(rune(0x2800 + int(bits)))
		}

		if showGutter {
			label := ""
			switch r {
			case 0:
				label = downLabel
			case h - 1:
				label = upLabel
			}
			b.WriteString(StyleDim.Render(fmt.Sprintf("%*s", gutterW, label)))
			b.WriteString(" ")
		}
		b.WriteString(style.Render(cells.String()))
		if r < h-1 {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// sampleIndex maps braille sub-column sx (0 = oldest/left) to a sample index
// with the newest sample pinned to the right edge. Returns -1 when there are no
// samples.
func sampleIndex(sx, subCols, n int) int {
	if n <= 0 {
		return -1
	}
	if n == 1 || subCols <= 1 {
		return n - 1
	}
	frac := float64(sx) / float64(subCols-1)
	return int(math.Round(frac * float64(n-1)))
}

func seriesMax(vals []float64) float64 {
	m := 0.0
	for _, v := range vals {
		if v > m {
			m = v
		}
	}
	return m
}

// shade returns hex scaled to brightness f = 0.4 + 0.6*t (t in [0,1]); the
// gradient never goes fully dark, so even the centre of an area stays visible.
func shade(hex string, t float64) lipgloss.Color {
	t = clampFloat(t, 0, 1)
	r, g, bl := hexToRGB(hex)
	f := 0.4 + 0.6*t
	return lipgloss.Color(fmt.Sprintf("#%02X%02X%02X",
		clampByte(float64(r)*f), clampByte(float64(g)*f), clampByte(float64(bl)*f)))
}

func hexToRGB(hex string) (int, int, int) {
	hex = strings.TrimPrefix(hex, "#")
	if len(hex) != 6 {
		return 255, 255, 255
	}
	var r, g, b int
	if _, err := fmt.Sscanf(hex, "%02x%02x%02x", &r, &g, &b); err != nil {
		return 255, 255, 255
	}
	return r, g, b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampByte(v float64) int {
	return clampInt(int(math.Round(v)), 0, 255)
}

// renderSparkline renders the latency series as a one-row braille sparkline,
// coloured per column with a green→orange→red heat gradient by absolute latency
// (low is good/green, high is bad/red) — the btop look. Column height is
// normalised to the window's peak so variation over time stays visible, newest
// on the right. The returned string already carries per-cell colour. Returns ""
// when w<=0 or len(vals)==0, and is safe on a single sample.
func renderSparkline(vals []float64, w int) string {
	if w <= 0 || len(vals) == 0 {
		return ""
	}
	n := len(vals)
	peak := seriesMax(vals)
	// Height scale: at least 100 ms so a steady low-latency line sits low rather
	// than filling the row, while larger spikes stretch up to the window peak.
	scale := peak
	if scale < 100 {
		scale = 100
	}
	subCols := w * 2

	// A single braille row has 4 vertical dots: top→bottom bits are
	// {0x01,0x02,0x04,0x40} (left column) and {0x08,0x10,0x20,0x80} (right).
	leftBits := [4]byte{0x01, 0x02, 0x04, 0x40}
	rightBits := [4]byte{0x08, 0x10, 0x20, 0x80}

	fills := make([]int, subCols)    // dots lit from the bottom, 0..4
	heat := make([]float64, subCols) // latency (ms) at each sub-column
	for sx := 0; sx < subCols; sx++ {
		if idx := sampleIndex(sx, subCols, n); idx >= 0 && idx < n {
			heat[sx] = vals[idx]
			if vals[idx] > 0 { // floor of 1 keeps the baseline a continuous line
				fills[sx] = clampInt(int(math.Round(vals[idx]/scale*4)), 1, 4)
			}
		}
	}

	var b strings.Builder
	for c := 0; c < w; c++ {
		lx, rx := c*2, c*2+1
		var bits byte
		for d := 0; d < fills[lx]; d++ {
			bits |= leftBits[3-d] // fill upward from the bottom dot
		}
		for d := 0; d < fills[rx]; d++ {
			bits |= rightBits[3-d]
		}
		ms := heat[lx] // colour the cell by its hotter (higher-latency) sub-column
		if heat[rx] > ms {
			ms = heat[rx]
		}
		cell := string(rune(0x2800 + int(bits)))
		b.WriteString(lipgloss.NewStyle().Foreground(latencyHeat(ms)).Render(cell))
	}
	return b.String()
}

// latencyHeat maps a latency in ms to a green→orange→red colour using the
// theme's success/warning/error stops: good (low) latency is green, bad (high)
// is red, interpolated through orange.
func latencyHeat(ms float64) lipgloss.Color {
	stops := []struct {
		at  float64
		hex string
	}{
		{0, string(ColorSuccess)},   // green
		{120, string(ColorWarning)}, // orange
		{300, string(ColorError)},   // red
	}
	if ms <= stops[0].at {
		return ColorSuccess
	}
	for i := 1; i < len(stops); i++ {
		if ms <= stops[i].at {
			t := (ms - stops[i-1].at) / (stops[i].at - stops[i-1].at)
			return lerpColor(stops[i-1].hex, stops[i].hex, t)
		}
	}
	return ColorError
}

// lerpColor linearly interpolates between two #RRGGBB colours (t in [0,1]).
func lerpColor(aHex, bHex string, t float64) lipgloss.Color {
	t = clampFloat(t, 0, 1)
	ar, ag, ab := hexToRGB(aHex)
	br, bg, bb := hexToRGB(bHex)
	return lipgloss.Color(fmt.Sprintf("#%02X%02X%02X",
		clampByte(float64(ar)+(float64(br)-float64(ar))*t),
		clampByte(float64(ag)+(float64(bg)-float64(ag))*t),
		clampByte(float64(ab)+(float64(bb)-float64(ab))*t)))
}
