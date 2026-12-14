//go:build darwin

package vpn

// sysctlHardener is a no-op on macOS. The Linux version sets ARP/rp_filter
// sysctls (F-10); there is no equivalent knob used here on macOS.
type sysctlHardener struct{}

func newSysctlHardener() *sysctlHardener { return &sysctlHardener{} }
func (h *sysctlHardener) Apply()         {}
func (h *sysctlHardener) Revert()        {}
