package scsi

import (
	"errors"
	"time"

	"github.com/FoxDenHome/core/tapemgr/internal/goscsi"
	scsidefs "github.com/FoxDenHome/core/tapemgr/internal/goscsi/godefs/scsi"
)

// TestUnitReady has no data phase; readiness is reported via CHECK CONDITION + sense data
func (d *SCSIDevice) TestUnitReady() (bool, error) {
	// Buffer is unused by the device, but goscsi requires a non-empty one
	err := d.doRequest([]byte{
		scsidefs.TEST_UNIT_READY, 0x00, 0x00, 0x00, 0x00, 0x00,
	}, make([]byte, 6), 0)
	if err == nil {
		return true, nil
	}

	var scsiErr *goscsi.Error
	if errors.As(err, &scsiErr) {
		switch scsiErr.SenseKey() {
		case goscsi.SenseKeyNotReady, goscsi.SenseKeyUnitAttention:
			return false, nil
		}
	}
	return false, err
}

func (d *SCSIDevice) WaitForReady() error {
	for {
		ready, err := d.TestUnitReady()
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		time.Sleep(RETRY_DELAY_MIN)
	}
}
