//go:build linux

package vpn

func newKillSwitch() (KillSwitch, error) {
	ks, err := newLinuxKillSwitch()
	if err != nil {
		return nil, err
	}
	return ks, nil
}
