//go:build linux

package api

import (
	"fmt"
	"os"
)

// machineID returns the bytes used to derive the session-encryption key.
// On Linux this is the raw contents of /etc/machine-id. The bytes are returned
// UNCHANGED (including any trailing newline) so the derived key stays identical
// to earlier releases and existing encrypted sessions keep decrypting.
func machineID() ([]byte, error) {
	id, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return nil, fmt.Errorf("read /etc/machine-id: %w", err)
	}
	return id, nil
}
