package tui

import "time"

// rateHistory is a fixed-capacity ring of recent throughput/latency samples,
// most-recent-last. Pure; the TUI's unit-testable graph shaping lives here.
type rateHistory struct {
	rx, tx, lat []float64
	capN        int
}

func newRateHistory(capN int) rateHistory {
	if capN < 1 {
		capN = 1
	}
	return rateHistory{capN: capN}
}

func (h *rateHistory) push(rx, tx, lat float64) {
	h.rx = appendCap(h.rx, rx, h.capN)
	h.tx = appendCap(h.tx, tx, h.capN)
	h.lat = appendCap(h.lat, lat, h.capN)
}

func (h *rateHistory) series() (rx, tx, lat []float64) { return h.rx, h.tx, h.lat }

func (h *rateHistory) clear() { h.rx, h.tx, h.lat = nil, nil, nil }

func (h *rateHistory) resize(capN int) {
	if capN < 1 {
		capN = 1
	}
	h.capN = capN
	h.rx = trimTail(h.rx, capN)
	h.tx = trimTail(h.tx, capN)
	h.lat = trimTail(h.lat, capN)
}

func appendCap(s []float64, v float64, capN int) []float64 {
	s = append(s, v)
	if len(s) > capN {
		s = s[len(s)-capN:]
	}
	return s
}

func trimTail(s []float64, capN int) []float64 {
	if len(s) > capN {
		return s[len(s)-capN:]
	}
	return s
}

// rateFromDelta computes bytes/sec from two byte-counter samples over real
// elapsed time dt. Returns 0 for the first sample (dt<=0) or a non-monotonic
// counter (a reset). Used only by standalone mode (the daemon supplies rates).
func rateFromDelta(prevRx, prevTx, nowRx, nowTx int64, dt time.Duration) (rxRate, txRate float64) {
	secs := dt.Seconds()
	if secs <= 0 {
		return 0, 0
	}
	if nowRx >= prevRx {
		rxRate = float64(nowRx-prevRx) / secs
	}
	if nowTx >= prevTx {
		txRate = float64(nowTx-prevTx) / secs
	}
	return rxRate, txRate
}
