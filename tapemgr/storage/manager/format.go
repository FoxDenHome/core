package manager

import (
	"fmt"

	"github.com/FoxDenHome/core/tapemgr/ui"
)

func (m *Manager) FormatTape(barcode string) error {
	err := m.formatTapeKeepMounted(barcode)
	_ = m.drive.Unmount()
	if err != nil {
		return err
	}

	return nil
}

func (m *Manager) formatTapeKeepMounted(barcode string) error {
	tape := m.inventory.GetOrCreateTape(barcode)

	err := m.loadTape(tape)
	if err != nil {
		return err
	}

	if DryRun {
		return nil
	}

	ui.SetPhase("Formatting tape %s", barcode)
	err = m.drive.Format(barcode)
	if err != nil {
		return fmt.Errorf("failed to format tape %s: %v", barcode, err)
	}

	ui.SetPhase("Mounting tape %s", barcode)
	err = m.drive.Mount()
	if err != nil {
		return fmt.Errorf("failed to mount tape %s: %v", barcode, err)
	}

	return m.scanCurrentTape()
}
