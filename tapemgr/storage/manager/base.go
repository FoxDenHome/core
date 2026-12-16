package manager

import (
	"fmt"

	"github.com/FoxDenHome/core/tapemgr/scsi/drive"
	"github.com/FoxDenHome/core/tapemgr/scsi/loader"
	"github.com/FoxDenHome/core/tapemgr/storage/encryption"
	"github.com/FoxDenHome/core/tapemgr/storage/inventory"
	"github.com/FoxDenHome/core/tapemgr/ui"
)

var DryRun = true

type Manager struct {
	file *encryption.FileCryptor
	path *encryption.PathCryptor

	inventory          *inventory.Inventory
	loader             *loader.TapeLoader
	drive              *drive.TapeDrive
	loaderDriveAddress uint16

	currentTape inventory.Tape
}

func New(
	file *encryption.FileCryptor,
	path *encryption.PathCryptor,
	inventory *inventory.Inventory,
	loader *loader.TapeLoader,
	drive *drive.TapeDrive,
) (*Manager, error) {
	serialNumber, err := drive.SerialNumber()
	if err != nil {
		return nil, fmt.Errorf("failed to get tape drive serial number: %v", err)
	}

	address, err := loader.DriveAddressBySerial(serialNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to get tape drive address by serial %s: %v", serialNumber, err)
	}

	return &Manager{
		file: file,
		path: path,

		inventory:          inventory,
		loader:             loader,
		drive:              drive,
		loaderDriveAddress: address,
	}, nil
}

// reportTape passes the current tape's usage on to the status display.
func (m *Manager) reportTape() {
	if m.currentTape == nil {
		ui.SetTape("", 0, 0)
		return
	}
	ui.SetTape(m.currentTape.GetBarcode(), m.currentTape.GetSize(), m.currentTape.GetFree())
}
