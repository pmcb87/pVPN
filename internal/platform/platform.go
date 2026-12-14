// Package platform holds sentinels shared by per-OS implementations.
package platform

import "errors"

// ErrUnsupported is returned by a darwin (or linux) stub for behaviour
// that the current milestone has not implemented on this OS yet.
var ErrUnsupported = errors.New("pvpn: not supported on this platform")
