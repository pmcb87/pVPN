package daemon

import (
	"context"
	"time"
)

type rateSample struct {
	rx, tx int64
	at     time.Time
}

// rateTracker averages byte-rate over the last few intervals (§10).
type rateTracker struct {
	samples []rateSample // most recent last; capped at maxRateSamples
}

const maxRateSamples = 4 // 4 samples => up to 3 intervals

func (t *rateTracker) Reset() { t.samples = t.samples[:0] }

func (t *rateTracker) Add(rx, tx int64, at time.Time) {
	t.samples = append(t.samples, rateSample{rx, tx, at})
	if len(t.samples) > maxRateSamples {
		t.samples = t.samples[len(t.samples)-maxRateSamples:]
	}
}

// Rates returns averaged rx/tx bytes per second over the retained intervals.
func (t *rateTracker) Rates() (rxRate, txRate int64) {
	if len(t.samples) < 2 {
		return 0, 0
	}
	var rxSum, txSum, secs float64
	for i := 1; i < len(t.samples); i++ {
		dt := t.samples[i].at.Sub(t.samples[i-1].at).Seconds()
		if dt <= 0 {
			continue
		}
		rxSum += nonNegDelta(t.samples[i].rx, t.samples[i-1].rx)
		txSum += nonNegDelta(t.samples[i].tx, t.samples[i-1].tx)
		secs += dt
	}
	if secs == 0 {
		return 0, 0
	}
	return int64(rxSum / secs), int64(txSum / secs)
}

func nonNegDelta(cur, prev int64) float64 {
	if cur < prev { // counter reset (reconnect)
		return 0
	}
	return float64(cur - prev)
}

// measureLatency times one probe. probe should perform the DNS query; now is
// injectable for tests.
func measureLatency(ctx context.Context, now func() time.Time, probe func(context.Context) error) (int64, error) {
	start := now()
	if err := probe(ctx); err != nil {
		return 0, err
	}
	ms := now().Sub(start).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return ms, nil
}
