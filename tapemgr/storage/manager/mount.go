package manager

import (
	"fmt"
	"log"

	"github.com/FoxDenHome/core/tapemgr/ui"
	"github.com/FoxDenHome/core/tapemgr/util"
)

func (m *Manager) MountTapeWait(barcode string) error {
	tape := m.inventory.GetOrCreateTape(barcode)

	if DryRun {
		m.currentTape = tape
		return nil
	}

	err := m.loadAndMount(tape)
	if err != nil {
		return err
	}

	log.Printf("Mounted tape %s", barcode)
	m.currentTape = tape

	err = m.scanCurrentTape()
	if err != nil {
		return err
	}

	select {
	case <-m.drive.UnmountedChan():
	case <-util.InterruptChan():
		// UnmountAndUnload does the actual unmount
	}
	return nil
}

func (m *Manager) UnmountAndUnload() error {
	m.currentTape = nil
	m.reportTape()
	ui.SetPhase("Unloading tape")
	if DryRun {
		return nil
	}

	err := m.drive.Unmount()
	if err != nil {
		return fmt.Errorf("unmounting drive: %w", err)
	}

	err = m.drive.Eject()
	if err != nil {
		return fmt.Errorf("ejecting tape from drive: %w", err)
	}

	err = m.loader.MoveDriveTapeToStorage(m.loaderDriveAddress)
	if err != nil {
		return fmt.Errorf("moving tape from drive %d to storage: %w", m.loaderDriveAddress, err)
	}

	return nil
}
