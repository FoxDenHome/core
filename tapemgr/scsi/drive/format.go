package drive

import (
	"os/exec"
	"syscall"

	"github.com/FoxDenHome/core/tapemgr/ui"
)

func (d *TapeDrive) Format(barcode string) error {
	if d.isMounted() {
		return ErrAlreadyMounted
	}

	serial := barcode[:6]

	cmd := exec.Command("mkltfs", "--device", d.DevicePath, "-n", barcode, "-s", serial, "-f")
	out := ui.CommandOutput()
	defer func() {
		_ = out.Close()
	}()
	cmd.Stdout = out
	cmd.Stderr = out
	// Keep terminal signals (Ctrl+C) away from it, an interrupted format would leave a broken tape
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Run()
}
