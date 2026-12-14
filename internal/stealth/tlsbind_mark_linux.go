//go:build linux

package stealth

import "syscall"

// setSockMark sets SO_MARK on fd so WireGuard-over-TLS packets are
// marked for pVPN's policy routing.
func setSockMark(fd, mark int) error {
	return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_MARK, mark)
}
