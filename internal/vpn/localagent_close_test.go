package vpn

import (
	"sync/atomic"
	"testing"
	"time"
)

// TestCloseWithTimeout_FastCloseRuns verifies the close function is actually
// invoked and the helper reports completion when close returns promptly.
func TestCloseWithTimeout_FastCloseRuns(t *testing.T) {
	var ran atomic.Bool
	ok := closeWithTimeout(func() { ran.Store(true) }, time.Second)
	if !ok {
		t.Fatal("closeWithTimeout reported timeout for a fast close")
	}
	if !ran.Load() {
		t.Fatal("closeWithTimeout did not run the close function")
	}
}

// TestCloseWithTimeout_BoundsHungClose is the regression guard for the teardown
// deadlock: a close that never returns (go-vpn-lib's AgentConnection.Close over
// a wedged tunnel) must not stall the caller. The helper must return ~promptly
// and report the timeout so teardown can go on to flush the kill switch.
func TestCloseWithTimeout_BoundsHungClose(t *testing.T) {
	release := make(chan struct{})
	defer close(release) // let the abandoned goroutine exit when the test ends

	start := time.Now()
	ok := closeWithTimeout(func() { <-release }, 50*time.Millisecond)
	elapsed := time.Since(start)

	if ok {
		t.Fatal("closeWithTimeout reported completion for a hung close")
	}
	if elapsed > time.Second {
		t.Fatalf("closeWithTimeout did not bound the wait: took %v", elapsed)
	}
}
