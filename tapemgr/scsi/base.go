package scsi

import (
	"errors"
	"log"
	"runtime"
	"time"

	"github.com/FoxDenHome/core/tapemgr/internal/goscsi"
	"golang.org/x/sys/unix"
)

// How long to keep retrying a command the device reported as transiently failed
var RETRY_TIMEOUT = 2 * time.Minute

const (
	RETRY_DELAY_MIN = 500 * time.Millisecond
	RETRY_DELAY_MAX = 10 * time.Second
)

type SCSIDevice struct {
	dev goscsi.Dev
}

func Open(path string) (*SCSIDevice, error) {
	dev, err := goscsi.Open(path)
	if err != nil {
		return nil, err
	}
	return &SCSIDevice{dev: dev}, nil
}

func (d *SCSIDevice) Close() error {
	return d.dev.Close()
}

// isErrorRetryable reports whether the device rejected the command without executing it
// for a reason that is expected to clear up by itself (e.g. library busy or a pending unit attention)
func isErrorRetryable(err error) bool {
	var scsiErr *goscsi.Error
	if !errors.As(err, &scsiErr) {
		return false
	}
	switch scsiErr.SenseKey() {
	case goscsi.SenseKeyUnitAttention, goscsi.SenseKeyAbortedCommand:
		return true
	case goscsi.SenseKeyNotReady:
		// 0x3A = medium not present, which will not resolve itself
		return scsiErr.ASC() != 0x3A
	}
	return false
}

// doRequest runs the SG_IO with all signals blocked on its thread. A signal
// (e.g. Go's SIGURG preemption) interrupting the wait makes the kernel orphan
// the in-flight command and the restarted ioctl queue it again; long commands
// like UNLOAD pile up orphans until sg reports "queue full" (EDOM)
func (d *SCSIDevice) doRequest(req []byte, resp []byte, timeout time.Duration) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var all, old unix.Sigset_t
	for i := range all.Val {
		all.Val[i] = ^all.Val[i]
	}
	if err := unix.PthreadSigmask(unix.SIG_BLOCK, &all, &old); err != nil {
		return err
	}
	defer func() {
		_ = unix.PthreadSigmask(unix.SIG_SETMASK, &old, nil)
	}()

	if timeout > 0 {
		return d.dev.RequestWithTimeout(req, resp, nil, timeout)
	}
	return d.dev.Request(req, resp, nil)
}

func (d *SCSIDevice) requestRetry(req []byte, respLen int, timeout time.Duration) ([]byte, error) {
	resp := make([]byte, respLen)
	deadline := time.Now().Add(RETRY_TIMEOUT)
	delay := RETRY_DELAY_MIN
	for {
		err := d.doRequest(req, resp, timeout)
		if err == nil {
			return resp, nil
		}
		if !isErrorRetryable(err) || time.Now().Add(delay).After(deadline) {
			return nil, err
		}
		log.Printf("SCSI command 0x%02x failed, retrying in %v: %v", req[0], delay, err)
		time.Sleep(delay)
		delay = min(delay*2, RETRY_DELAY_MAX)
	}
}

func (d *SCSIDevice) request(req []byte, respLen int) ([]byte, error) {
	return d.requestRetry(req, respLen, 0)
}

func (d *SCSIDevice) requestWithTimeout(req []byte, respLen int, timeout time.Duration) ([]byte, error) {
	return d.requestRetry(req, respLen, timeout)
}

func (d *SCSIDevice) SerialNumber() (string, error) {
	str, err := d.dev.SerialNumber()
	return str.String(), err
}
