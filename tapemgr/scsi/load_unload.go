package scsi

import (
	"errors"
	"time"

	"github.com/FoxDenHome/core/tapemgr/internal/goscsi"
	scsidefs "github.com/FoxDenHome/core/tapemgr/internal/goscsi/godefs/scsi"
)

// Unload rewinds and ejects the tape so the library can pick it out of the drive
// A drive without a tape (or with an already ejected one) is not an error
func (d *SCSIDevice) Unload() error {
	// LOAD UNLOAD shares its opcode with START STOP UNIT; LOAD bit clear = unload
	_, err := d.requestWithTimeout([]byte{
		scsidefs.START_STOP, 0x00, 0x00, 0x00, 0x00, 0x00,
	}, 6, time.Minute*10)

	var scsiErr *goscsi.Error
	if errors.As(err, &scsiErr) && scsiErr.SenseKey() == goscsi.SenseKeyNotReady && scsiErr.ASC() == 0x3A {
		return nil
	}
	return err
}
