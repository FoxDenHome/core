package output

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"syscall"
	"unsafe"
)

// CrosEC is the embedded controller of a Framework laptop. Its firmware lacks the commands
// the kernel wants before it offers pwmN in hwmon, so this speaks to it directly.
type CrosEC struct {
	Path string // /dev/cros_ec
}

const (
	ecCmdSetFanDuty  = 0x0024 // EC_CMD_PWM_SET_FAN_DUTY
	ecCmdAutoFanCtrl = 0x0052 // EC_CMD_THERMAL_AUTO_FAN_CTRL

	// struct cros_ec_command: version, command, outsize, insize, result (u32), then data
	ecHeader = 20
	// CROS_EC_DEV_IOCXCMD: _IOWR(0xEC, 0, struct cros_ec_command)
	ecIoctl = 3<<30 | ecHeader<<16 | 0xEC<<8
)

func ecRequest(command uint32, params []byte) []byte {
	buf := make([]byte, ecHeader+len(params))
	binary.NativeEndian.PutUint32(buf[4:], command)
	binary.NativeEndian.PutUint32(buf[8:], uint32(len(params)))
	binary.NativeEndian.PutUint32(buf[16:], 0xff)
	copy(buf[ecHeader:], params)
	return buf
}

func (c *CrosEC) command(command uint32, params []byte) error {
	file, err := os.OpenFile(c.Path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	buf := ecRequest(command, params)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), ecIoctl, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return fmt.Errorf("EC command %#x: %w", command, errno)
	}
	if result := binary.NativeEndian.Uint32(buf[16:]); result != 0 {
		return fmt.Errorf("EC command %#x: result %d", command, result)
	}
	return nil
}

// Set sets the duty (%) of all fans, which takes them from the EC's own control. (Version 0
// of the command is for all fans.)
func (c *CrosEC) Set(duty float64) error {
	var params [4]byte
	binary.LittleEndian.PutUint32(params[:], uint32(math.Round(duty)))
	return c.command(ecCmdSetFanDuty, params[:])
}

// Auto gives all fans back to the EC.
func (c *CrosEC) Auto() error { return c.command(ecCmdAutoFanCtrl, nil) }
