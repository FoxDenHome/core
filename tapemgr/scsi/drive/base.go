package drive

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"

	"github.com/FoxDenHome/core/tapemgr/scsi"
)

var (
	ErrAlreadyMounted = errors.New("tape drive is already mounted")
	ErrLTFSExited     = errors.New("ltfs command exited unexpectedly")

	validTapeDriveRegex = regexp.MustCompilePOSIX("^nst[0-9]+$")
)

type TapeDrive struct {
	DevicePath  string
	GenericPath string

	mountPoint string
	mountDone  chan struct{}
	mountProc  *exec.Cmd
}

func NewTapeDrive(rawDevicePath string, mountPoint string) (*TapeDrive, error) {
	devices, genericPath, err := scsi.GetDeviceNames(rawDevicePath, "scsi_tape")
	if err != nil {
		return nil, err
	}

	devicePath := ""
	for _, device := range devices {
		if !validTapeDriveRegex.MatchString(device) {
			continue
		}
		if devicePath != "" {
			return nil, fmt.Errorf("found at least two tape drives for %s: %s and %s", rawDevicePath, devicePath, device)
		}
		devicePath = device
	}

	return &TapeDrive{
		DevicePath:  fmt.Sprintf("/dev/%s", devicePath),
		GenericPath: fmt.Sprintf("/dev/%s", genericPath),
		mountPoint:  mountPoint,
	}, nil
}

func (d *TapeDrive) SerialNumber() (string, error) {
	dev, err := scsi.Open(d.GenericPath)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = dev.Close()
	}()

	return dev.SerialNumber()
}

func (d *TapeDrive) MountPoint() string {
	return d.mountPoint
}

// Eject rewinds and unloads the tape, which the library requires before it can move it out of the drive
func (d *TapeDrive) Eject() error {
	dev, err := scsi.Open(d.GenericPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = dev.Close()
	}()

	return dev.Unload()
}
