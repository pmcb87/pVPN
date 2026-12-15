package daemon

import (
	"sync/atomic"
	"testing"
	"time"
)

// TestRunBounded_FastFnCompletes verifies fn runs and the helper reports
// completion when fn returns within the deadline.
func TestRunBounded_FastFnCompletes(t *testing.T) {
	var ran atomic.Bool
	ok := runBounded(time.Second, func() { ran.Store(true) })
	if !ok {
		t.Fatal("runBounded reported timeout for a fast fn")
	}
	if !ran.Load() {
		t.Fatal("runBounded did not run fn")
	}
}

// TestRunBounded_BoundsHungFn is the regression guard for the shutdown hang:
// a wedged fn (a monitor goroutine stuck mid-callback) must not block the
// caller. runBounded must return ~promptly and report the timeout so Stop can
// go on to restore the network.
func TestRunBounded_BoundsHungFn(t *testing.T) {
	release := make(chan struct{})
	defer close(release) // let the abandoned goroutine exit when the test ends

	start := time.Now()
	ok := runBounded(50*time.Millisecond, func() { <-release })
	elapsed := time.Since(start)

	if ok {
		t.Fatal("runBounded reported completion for a hung fn")
	}
	if elapsed > time.Second {
		t.Fatalf("runBounded did not bound the wait: took %v", elapsed)
	}
}
