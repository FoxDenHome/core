package loader

import (
	"fmt"

	"github.com/FoxDenHome/core/tapemgr/scsi"
)

const LOADER_MAX_ELEMENTS = 255

type TapeLoader struct {
	DevicePath string
}

func NewTapeLoader(devicePath string) (*TapeLoader, error) {
	devCandidates, _, err := scsi.GetDeviceNames(devicePath, "scsi_changer")
	if err != nil {
		return nil, err
	}

	if len(devCandidates) != 1 {
		return nil, fmt.Errorf("expected 1 changer device for %s (got %d): %v", devicePath, len(devCandidates), devCandidates)
	}

	return &TapeLoader{
		DevicePath: fmt.Sprintf("/dev/%s", devCandidates[0]),
	}, nil
}
