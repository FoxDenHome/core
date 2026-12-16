package manager

import (
	"fmt"
	"log"

	"github.com/FoxDenHome/core/tapemgr/scsi/loader"
	"github.com/FoxDenHome/core/tapemgr/storage/inventory"
	"github.com/FoxDenHome/core/tapemgr/ui"
	"github.com/FoxDenHome/core/tapemgr/util"
)

const (
	TAPE_SIZE_SPARE     = 1024 * 1024 * 1024 // 1 GB
	TAPE_SIZE_NEW_SPARE = 2 * TAPE_SIZE_SPARE

	TOMBSTONE_SIZE_SPARE = 4 * 1024 * 1024 // 4 MB
)

func (m *Manager) loadForSize(size int64) error {
	if m.currentTape != nil && m.currentTape.GetFree() >= size+TAPE_SIZE_SPARE {
		return nil
	}

	err := util.CheckInterrupted()
	if err != nil {
		return err
	}

	ui.SetPhase("Looking for a tape with %s free", util.FormatSize(size+TAPE_SIZE_SPARE))

	if !DryRun {
		err = m.drive.Unmount()
		if err != nil {
			return fmt.Errorf("failed to unmount drive: %v", err)
		}
	}

	for _, tape := range m.inventory.GetTapesSortByFreeDesc() {
		if tape.GetFree() >= size+TAPE_SIZE_NEW_SPARE {
			return m.loadAndMount(tape)
		}
	}

	volumeTags, err := m.loader.GetVolumeTags()
	if err != nil {
		return fmt.Errorf("failed to get volume tags: %v", err)
	}

	for _, barcode := range volumeTags {
		if barcode == "" || loader.IsCleaningTape(barcode) {
			continue
		}
		if !m.inventory.HasTape(barcode) {
			// Found unused new tape!
			return m.formatTapeKeepMounted(barcode)
		}
	}

	return nil
}

func (m *Manager) loadTape(tape inventory.Tape) error {
	if tape.Equals(m.currentTape) {
		return nil
	}

	log.Printf("Loading tape %s to drive %d", tape.GetBarcode(), m.loaderDriveAddress)
	ui.SetPhase("Loading tape %s", tape.GetBarcode())

	if DryRun {
		m.currentTape = tape
		m.reportTape()
		return nil
	}

	// The old tape is about to leave the drive
	ui.SetTape("", 0, 0)

	err := m.drive.Unmount()
	if err != nil {
		return fmt.Errorf("failed to unmount drive: %v", err)
	}

	err = m.drive.Eject()
	if err != nil {
		return fmt.Errorf("failed to eject tape from drive: %v", err)
	}

	err = m.loader.MoveTapeToDrive(m.loaderDriveAddress, tape.GetBarcode())
	if err != nil {
		return fmt.Errorf("failed to move tape %s: %v", tape.GetBarcode(), err)
	}

	m.currentTape = tape
	m.reportTape()
	return nil
}

func (m *Manager) loadAndMount(tape inventory.Tape) error {
	if tape.Equals(m.currentTape) {
		return nil
	}

	err := m.loadTape(tape)
	if err != nil {
		return err
	}

	if DryRun {
		return nil
	}

	ui.SetPhase("Mounting tape %s", tape.GetBarcode())
	err = m.drive.Mount()
	if err != nil {
		return fmt.Errorf("failed to mount tape %s in drive: %v", tape.GetBarcode(), err)
	}

	return nil
}
