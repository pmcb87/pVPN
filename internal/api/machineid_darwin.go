//go:build darwin

package api

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// machineID returns the bytes used to derive the session-encryption key. On
// macOS this is the kern.uuid sysctl — the per-machine hardware UUID, stable
// across reboots and readable without root — so the session store works the
// same as it does on Linux with /etc/machine-id.
func machineID() ([]byte, error) {
	uuid, err := unix.Sysctl("kern.uuid")
	if err != nil {
		return nil, fmt.Errorf("read kern.uuid sysctl: %w", err)
	}
	if uuid == "" {
		return nil, fmt.Errorf("kern.uuid sysctl returned empty")
	}
	return []byte(uuid), nil
}
