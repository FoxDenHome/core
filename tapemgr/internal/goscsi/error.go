package goscsi

import "github.com/FoxDenHome/core/tapemgr/internal/goscsi/internal/sgio"

// Error is returned by Request/RequestWithTimeout when the device reports a failure.
type Error = sgio.Error

// Sense keys (SPC-4)
const (
	SenseKeyNoSense        = 0x0
	SenseKeyRecoveredError = 0x1
	SenseKeyNotReady       = 0x2
	SenseKeyMediumError    = 0x3
	SenseKeyHardwareError  = 0x4
	SenseKeyIllegalRequest = 0x5
	SenseKeyUnitAttention  = 0x6
	SenseKeyDataProtect    = 0x7
	SenseKeyBlankCheck     = 0x8
	SenseKeyAbortedCommand = 0xB
)
