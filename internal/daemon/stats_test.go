package daemon

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRateTracker_LinearGrowth(t *testing.T) {
	var rt rateTracker
	base := time.Unix(1_000_000, 0)
	// 2 s spacing; rx grows 2000 B / interval (1000 B/s), tx 600 B / interval (300 B/s).
	for i := 0; i < 3; i++ {
		rt.Add(int64(i)*2000, int64(i)*600, base.Add(time.Duration(i)*2*time.Second))
	}
	rx, tx := rt.Rates()
	if rx != 1000 || tx != 300 {
		t.Fatalf("Rates() = (%d, %d), want (1000, 300)", rx, tx)
	}
}

func TestRateTracker_FewerThanTwoSamples(t *testing.T) {
	var rt rateTracker
	if rx, tx := rt.Rates(); rx != 0 || tx != 0 {
		t.Fatalf("empty Rates() = (%d, %d), want (0, 0)", rx, tx)
	}
	rt.Add(5000, 5000, time.Unix(1_000_000, 0))
	if rx, tx := rt.Rates(); rx != 0 || tx != 0 {
		t.Fatalf("one-sample Rates() = (%d, %d), want (0, 0)", rx, tx)
	}
}

func TestRateTracker_CounterResetContributesZero(t *testing.T) {
	var rt rateTracker
	base := time.Unix(1_000_000, 0)
	rt.Add(10_000, 10_000, base)
	// Reconnect: counters drop back to a small value. The negative delta must
	// contribute 0 bytes (not a huge or negative spike) over its interval.
	rt.Add(100, 100, base.Add(2*time.Second))
	rx, tx := rt.Rates()
	if rx != 0 || tx != 0 {
		t.Fatalf("after reset Rates() = (%d, %d), want (0, 0)", rx, tx)
	}
	// Next interval grows normally by 2000 B; reset interval counts 0 bytes
	// but its 2 s still counts: (0 + 2000) / 4 s = 500 B/s.
	rt.Add(2100, 2100, base.Add(4*time.Second))
	rx, tx = rt.Rates()
	if rx != 500 || tx != 500 {
		t.Fatalf("post-reset Rates() = (%d, %d), want (500, 500)", rx, tx)
	}
}

func TestRateTracker_OnlyLastThreeIntervals(t *testing.T) {
	var rt rateTracker
	base := time.Unix(1_000_000, 0)
	// First interval is a huge burst; it must be dropped once 5 samples are added.
	rt.Add(0, 0, base)
	rt.Add(1_000_000, 1_000_000, base.Add(2*time.Second))
	// Then three steady intervals of 2000 B / 2 s = 1000 B/s.
	cum := int64(1_000_000)
	for i := 2; i <= 4; i++ {
		cum += 2000
		rt.Add(cum, cum, base.Add(time.Duration(i)*2*time.Second))
	}
	if got := len(rt.samples); got != maxRateSamples {
		t.Fatalf("retained %d samples, want %d", got, maxRateSamples)
	}
	rx, tx := rt.Rates()
	if rx != 1000 || tx != 1000 {
		t.Fatalf("Rates() = (%d, %d), want (1000, 1000)", rx, tx)
	}
}

func TestRateTracker_IrregularSpacingWeightsByTime(t *testing.T) {
	var rt rateTracker
	base := time.Unix(1_000_000, 0)
	rt.Add(0, 0, base)
	rt.Add(2000, 0, base.Add(2*time.Second))
	// A 6 s gap (wake/skip) with 2000 more bytes: total 4000 B / 8 s = 500 B/s,
	// not the mean of the per-interval rates (1000 and 333).
	rt.Add(4000, 0, base.Add(8*time.Second))
	rx, tx := rt.Rates()
	if rx != 500 || tx != 0 {
		t.Fatalf("Rates() = (%d, %d), want (500, 0)", rx, tx)
	}
}

func TestRateTracker_NonPositiveIntervalIgnored(t *testing.T) {
	var rt rateTracker
	base := time.Unix(1_000_000, 0)
	rt.Add(0, 0, base)
	rt.Add(500, 500, base) // dt == 0
	if rx, tx := rt.Rates(); rx != 0 || tx != 0 {
		t.Fatalf("zero-dt Rates() = (%d, %d), want (0, 0)", rx, tx)
	}
}

func TestRateTracker_Reset(t *testing.T) {
	var rt rateTracker
	base := time.Unix(1_000_000, 0)
	rt.Add(0, 0, base)
	rt.Add(2000, 2000, base.Add(2*time.Second))
	rt.Reset()
	if rx, tx := rt.Rates(); rx != 0 || tx != 0 {
		t.Fatalf("after Reset Rates() = (%d, %d), want (0, 0)", rx, tx)
	}
	if len(rt.samples) != 0 {
		t.Fatalf("after Reset len(samples) = %d, want 0", len(rt.samples))
	}
}

// fakeClock advances only when told to, so latency tests need no real sleeps.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestMeasureLatency_ReturnsProbeDuration(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	probe := func(context.Context) error {
		clk.t = clk.t.Add(42 * time.Millisecond)
		return nil
	}
	ms, err := measureLatency(context.Background(), clk.now, probe)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ms != 42 {
		t.Fatalf("latency = %d ms, want 42", ms)
	}
}

func TestMeasureLatency_ProbeError(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	boom := errors.New("dns timeout")
	probe := func(context.Context) error {
		clk.t = clk.t.Add(100 * time.Millisecond)
		return boom
	}
	ms, err := measureLatency(context.Background(), clk.now, probe)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if ms != 0 {
		t.Fatalf("latency = %d on error, want 0", ms)
	}
}

func TestMeasureLatency_ContextCancellation(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	probe := func(ctx context.Context) error { return ctx.Err() }
	ms, err := measureLatency(ctx, clk.now, probe)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if ms != 0 {
		t.Fatalf("latency = %d on cancel, want 0", ms)
	}
}

func TestMeasureLatency_NegativeClampedToZero(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	probe := func(context.Context) error {
		clk.t = clk.t.Add(-5 * time.Millisecond) // clock stepped backwards
		return nil
	}
	ms, err := measureLatency(context.Background(), clk.now, probe)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ms != 0 {
		t.Fatalf("latency = %d, want 0", ms)
	}
}
