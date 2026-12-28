package logins

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"

	"github.com/FoxDenHome/core/foxcompute/internal/collect"
)

// lock keeps the machine from sleeping.
type lock struct {
	release func()
	lost    <-chan error // gets one if it ends without release
}

// keepAwake holds a lock while there are claims, also those only announced, or the machine is
// available for new ones, which the hub decides (report.Orders.AwakeUntil). Not on battery:
// a laptop that is unplugged and closed has to sleep, and to hibernate before it is empty.
func (m *Manager) keepAwake() error {
	want := m.now().Before(m.awakeUntil) && !m.sys.onBattery()
	if m.awake != nil {
		select {
		case err := <-m.awake.lost:
			m.awake = nil
			if want {
				return err
			}
		default:
		}
	}
	switch {
	case want && m.awake == nil:
		l, err := m.sys.inhibit()
		if err != nil {
			return err
		}
		m.awake = l
	case !want && m.awake != nil:
		m.awake.release()
		m.awake = nil
	}
	return nil
}

func (systemd) onBattery() bool { return collect.OnBattery() }

// inhibit has systemd-inhibit hold the lock until cat's input ends, which it also does if we
// are killed. Only "sleep", as desktops take "idle" for keeping the screen on.
func (systemd) inhibit() (*lock, error) {
	cmd := exec.Command("systemd-inhibit", "--what=sleep", "--mode=block", "--who=foxcompute", "--why=Agents work on this machine, or can claim it", "cat")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	lost := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if err == nil {
			err = errors.New("it ended")
		}
		lost <- fmt.Errorf("systemd-inhibit: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}()
	return &lock{release: func() { _ = in.Close() }, lost: lost}, nil
}
