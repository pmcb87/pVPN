//go:build darwin

package vpn

import (
	"context"
	"time"
)

// M1: implement using the PF_ROUTE table so proxy-mode connects don't
// stall on the 90s WaitForDefaultRoute gate.
func hasDefaultRoute() bool { return false }

func WaitForDefaultRoute(ctx context.Context, timeout time.Duration) bool { return false }
