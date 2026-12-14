//go:build linux

package vpn

func newKillSwitch() (KillSwitch, error) {
	ks, err := NewKillSwitch()
	if err != nil {
		return nil, err
	}
	return ks, nil
}
