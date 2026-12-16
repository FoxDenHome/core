package sgio

import "fmt"

// Error is returned when the SCSI command did not complete successfully.
// It retains the status bytes and sense data so callers can decide how to react.
type Error struct {
	Status       uint8
	HostStatus   uint16
	DriverStatus uint16
	Sense        []byte
}

// SenseKey returns the sense key, or 0 (NO SENSE) if no valid sense data is present.
func (e *Error) SenseKey() uint8 {
	key, _, _, _ := e.decodeSense()
	return key
}

// ASC returns the additional sense code, or 0 if no valid sense data is present.
func (e *Error) ASC() uint8 {
	_, asc, _, _ := e.decodeSense()
	return asc
}

// ASCQ returns the additional sense code qualifier, or 0 if no valid sense data is present.
func (e *Error) ASCQ() uint8 {
	_, _, ascq, _ := e.decodeSense()
	return ascq
}

// HasSense reports whether the error carries decodable sense data.
func (e *Error) HasSense() bool {
	_, _, _, ok := e.decodeSense()
	return ok
}

func (e *Error) decodeSense() (key, asc, ascq uint8, ok bool) {
	if len(e.Sense) < 1 {
		return 0, 0, 0, false
	}
	switch e.Sense[0] & 0x7F {
	case 0x70, 0x71: // Fixed format
		if len(e.Sense) < 3 {
			return 0, 0, 0, false
		}
		key = e.Sense[2] & 0x0F
		if len(e.Sense) > 12 {
			asc = e.Sense[12]
		}
		if len(e.Sense) > 13 {
			ascq = e.Sense[13]
		}
		return key, asc, ascq, true
	case 0x72, 0x73: // Descriptor format
		if len(e.Sense) < 4 {
			return 0, 0, 0, false
		}
		return e.Sense[1] & 0x0F, e.Sense[2], e.Sense[3], true
	}
	return 0, 0, 0, false
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("scsi error: status=%#x host status=%#x driver status=%#x",
		e.Status, e.HostStatus, e.DriverStatus)
	if key, asc, ascq, ok := e.decodeSense(); ok {
		msg += fmt.Sprintf(" sense key=%#x asc=%#x ascq=%#x", key, asc, ascq)
	} else if len(e.Sense) > 0 {
		msg += fmt.Sprintf(" sense=%x", e.Sense)
	}
	return msg
}
