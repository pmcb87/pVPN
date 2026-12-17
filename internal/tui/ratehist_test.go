package tui

import (
	"testing"
	"time"
)

func TestRateHistory_PushEvictCap(t *testing.T) {
	h := newRateHistory(3)
	for i := 1; i <= 5; i++ {
		h.push(float64(i), float64(-i), float64(i*10))
	}
	rx, tx, lat := h.series()
	if got := []float64{3, 4, 5}; !eqF(rx, got) {
		t.Fatalf("rx=%v want %v", rx, got)
	}
	if got := []float64{-3, -4, -5}; !eqF(tx, got) {
		t.Fatalf("tx=%v want %v", tx, got)
	}
	if got := []float64{30, 40, 50}; !eqF(lat, got) {
		t.Fatalf("lat=%v want %v", lat, got)
	}
}

func TestRateHistory_ResizeShrinkKeepsNewest(t *testing.T) {
	h := newRateHistory(5)
	for i := 1; i <= 5; i++ {
		h.push(float64(i), 0, 0)
	}
	h.resize(2)
	rx, _, _ := h.series()
	if got := []float64{4, 5}; !eqF(rx, got) {
		t.Fatalf("after shrink rx=%v want %v", rx, got)
	}
	h.push(6, 0, 0)
	rx, _, _ = h.series()
	if got := []float64{5, 6}; !eqF(rx, got) {
		t.Fatalf("after push rx=%v want %v", rx, got)
	}
}

func TestRateHistory_ClearAndEmpty(t *testing.T) {
	h := newRateHistory(3)
	h.push(1, 2, 3)
	h.clear()
	if rx, _, _ := h.series(); len(rx) != 0 {
		t.Fatalf("clear left %v", rx)
	}
}

func TestRateFromDelta(t *testing.T) {
	rx, tx := rateFromDelta(100, 10, 300, 30, 2*time.Second)
	if rx != 100 || tx != 10 {
		t.Fatalf("got rx=%v tx=%v want 100,10", rx, tx)
	}
	if rx, tx := rateFromDelta(0, 0, 100, 100, 0); rx != 0 || tx != 0 {
		t.Fatalf("zero dt got %v,%v want 0,0", rx, tx)
	}
	if rx, _ := rateFromDelta(500, 0, 100, 0, time.Second); rx != 0 {
		t.Fatalf("reset got rx=%v want 0", rx)
	}
}

func TestSampleStandalone(t *testing.T) {
	t0 := time.Unix(1000, 0)
	// normal interval
	rx, tx := sampleStandalone(0, 0, 2000, 400, t0, t0.Add(2*time.Second))
	if rx != 1000 || tx != 200 {
		t.Fatalf("got %v,%v want 1000,200", rx, tx)
	}
	// first sample: zero prevAt → treat as no previous sample → 0,0 (no spike)
	if rx, tx := sampleStandalone(0, 0, 999999, 999999, time.Time{}, t0); rx != 0 || tx != 0 {
		t.Fatalf("first-sample got %v,%v want 0,0", rx, tx)
	}
}

func TestDueForSample(t *testing.T) {
	t0 := time.Unix(1000, 0)
	if !dueForSample(time.Time{}, t0) {
		t.Fatal("zero last must be due")
	}
	if !dueForSample(t0, t0.Add(2*time.Second)) {
		t.Fatal("2s elapsed must be due")
	}
	if dueForSample(t0, t0.Add(200*time.Millisecond)) {
		t.Fatal("200ms must NOT be due")
	}
}

func eqF(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
