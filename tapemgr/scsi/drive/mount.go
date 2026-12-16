package drive

import (
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/FoxDenHome/core/tapemgr/ui"
)

func (d *TapeDrive) Mount() error {
	if d.isMounted() {
		return nil
	}

	err := d.Unmount()
	if err != nil {
		return err
	}

	d.mountProc = exec.Command("ltfs", "-o", "devname="+d.GenericPath, "-f", "-o", "umask=077", "-o", "eject", "-o", "sync_type=unmount", d.mountPoint)
	out := ui.CommandOutput()
	d.mountProc.Stdout = out
	d.mountProc.Stderr = out
	// Keep terminal signals (Ctrl+C) away from it, we unmount it cleanly ourselves
	d.mountProc.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	err = d.mountProc.Start()
	if err != nil {
		_ = out.Close()
		return err
	}

	mountProc := d.mountProc
	mountDone := make(chan struct{})
	d.mountDone = mountDone
	go func() {
		_ = mountProc.Wait()
		_ = out.Close()
		close(mountDone)
	}()

	for {
		if !d.mountProcAlive() {
			return ErrLTFSExited
		}

		if d.isMounted() {
			return nil
		}
	}
}

func (d *TapeDrive) Unmount() (err error) {
	if d.mountProc == nil {
		return nil
	}

	if d.isMounted() {
		// LTFS writes its index and exits once unmounted
		err = syscall.Unmount(d.mountPoint, 0)
	} else if d.mountProcAlive() {
		// Not mounted (yet), so there is no index to write; let LTFS release the drive
		err = d.mountProc.Process.Signal(syscall.SIGTERM)
	}

	if err != nil {
		return
	}

	d.WaitForUnmount()
	d.mountProc = nil
	return nil
}

func (d *TapeDrive) WaitForUnmount() {
	<-d.UnmountedChan()
}

// UnmountedChan is closed once LTFS has exited
func (d *TapeDrive) UnmountedChan() <-chan struct{} {
	return d.mountDone
}

func (d *TapeDrive) mountProcAlive() bool {
	if d.mountProc == nil {
		return false
	}
	select {
	case <-d.mountDone:
		return false
	default:
		return true
	}
}

func (d *TapeDrive) isMounted() bool {
	mounts, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		panic(err)
	}

	for _, line := range strings.Split(string(mounts), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		if fields[1] == d.mountPoint {
			return true
		}
	}

	return false
}
