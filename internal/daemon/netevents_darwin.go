//go:build darwin

package daemon

// M2: implement macOS network-change (PF_ROUTE) and wake (clock-jump)
// detection (spec §8.5).
func newNetworkMonitor(onChange func()) netEvents { return noopEvents{} }
func newSleepMonitor(onWake func()) netEvents     { return noopEvents{} }
