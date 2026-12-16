package loader

import (
	"strings"

	"github.com/FoxDenHome/core/tapemgr/scsi"
	"github.com/FoxDenHome/core/tapemgr/scsi/element"
)

func (l *TapeLoader) GetVolumeTags() ([]string, error) {
	dev, err := scsi.Open(l.DevicePath)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = dev.Close()
	}()

	elements, err := dev.ReadElementStatus(element.ELEMENT_TYPE_ALL, 0, LOADER_MAX_ELEMENTS, true, true, false)
	if err != nil {
		return nil, err
	}

	var barcodes []string
	for _, elem := range elements {
		if elem.HasFlag(element.FLAG_FULL) {
			barcodes = append(barcodes, elem.VolumeTag)
		}
	}

	return barcodes, nil
}

// IsCleaningTape reports whether the barcode belongs to a cleaning cartridge.
// LTO cleaning cartridges use the "CU" (universal) or "Cn" media identifier
// suffix, and often a "CLN" prefix.
func IsCleaningTape(barcode string) bool {
	barcode = strings.ToUpper(barcode)
	if strings.HasPrefix(barcode, "CLN") {
		return true
	}
	return len(barcode) == 8 && barcode[6] == 'C'
}
