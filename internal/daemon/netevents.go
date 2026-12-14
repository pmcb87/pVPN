package daemon

// netEvents is a running monitor that can be stopped. The network-change and
// wake callbacks are wired at construction (per-OS).
type netEvents interface{ Stop() }

// noopEvents is a monitor that does nothing. It is returned on platforms
// without a monitor implementation and when a monitor fails to start, so the
// constructors never return a nil interface.
type noopEvents struct{}

func (noopEvents) Stop() {}
