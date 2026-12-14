//go:build darwin

package stealth

// setSockMark is a no-op on macOS: there is no SO_MARK. Loop prevention
// is handled by the host route to the server added by the macOS router.
// M2: confirm no marking is needed once the darwin router lands.
func setSockMark(fd, mark int) error { return nil }
