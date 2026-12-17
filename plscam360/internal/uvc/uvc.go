// Package uvc talks to a UVC camera's video node: V4L2 controls (the
// standard UVC ones the kernel maps) and raw extension unit queries
// (UVCIOC_CTRL_QUERY), plus finding the node and its extension units in
// sysfs.
package uvc

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ioctl request encoding (asm-generic/ioctl.h).
const (
	iocWrite = 1
	iocRead  = 2
)

func ioc(dir, typ, nr, size uintptr) uintptr {
	return dir<<30 | size<<16 | typ<<8 | nr
}

func iowr(typ byte, nr uintptr, size uintptr) uintptr {
	return ioc(iocRead|iocWrite, uintptr(typ), nr, size)
}

func ior(typ byte, nr uintptr, size uintptr) uintptr {
	return ioc(iocRead, uintptr(typ), nr, size)
}

// UVC request codes (linux/usb/video.h), the query of a UVCIOC_CTRL_QUERY.
const (
	QuerySetCur = 0x01
	QueryGetCur = 0x81
	QueryGetMin = 0x82
	QueryGetMax = 0x83
	QueryGetRes = 0x84
	QueryGetLen = 0x85
	QueryGetInf = 0x86
	QueryGetDef = 0x87
)

// GET_INFO capability bits.
const (
	InfoGet = 0x01
	InfoSet = 0x02
)

// uvcXUQuery is struct uvc_xu_control_query (linux/uvcvideo.h).
type uvcXUQuery struct {
	unit     uint8
	selector uint8
	query    uint8
	_        uint8
	size     uint16
	_        uint16
	data     uintptr
}

// v4l2Capability is struct v4l2_capability.
type v4l2Capability struct {
	driver       [16]byte
	card         [32]byte
	busInfo      [32]byte
	version      uint32
	capabilities uint32
	deviceCaps   uint32
	reserved     [3]uint32
}

// v4l2Control is struct v4l2_control.
type v4l2Control struct {
	id    uint32
	value int32
}

// v4l2QueryCtrl is struct v4l2_queryctrl.
type v4l2QueryCtrl struct {
	id           uint32
	typ          uint32
	name         [32]byte
	minimum      int32
	maximum      int32
	step         int32
	defaultValue int32
	flags        uint32
	reserved     [2]uint32
}

// v4l2QueryMenu is struct v4l2_querymenu (packed: 44 bytes).
type v4l2QueryMenu struct {
	id       uint32
	index    uint32
	name     [32]byte
	reserved uint32
}

var (
	uvcIOCCtrlQuery = iowr('u', 0x21, unsafe.Sizeof(uvcXUQuery{}))
	vidiocQueryCap  = ior('V', 0, unsafe.Sizeof(v4l2Capability{}))
	vidiocGCtrl     = iowr('V', 27, unsafe.Sizeof(v4l2Control{}))
	vidiocSCtrl     = iowr('V', 28, unsafe.Sizeof(v4l2Control{}))
	vidiocQueryCtrl = iowr('V', 36, unsafe.Sizeof(v4l2QueryCtrl{}))
	vidiocQueryMenu = iowr('V', 37, unsafe.Sizeof(v4l2QueryMenu{}))
)

// V4L2 device capability bits.
const capVideoCapture = 0x00000001

// V4L2 control flags.
const (
	CtrlFlagDisabled = 0x0001
	CtrlFlagInactive = 0x0010
)

// V4L2 control types.
const (
	CtrlTypeInteger = 1
	CtrlTypeBoolean = 2
	CtrlTypeMenu    = 3
)

// Device is an open video node. Its methods are safe for concurrent use:
// queries are serialized, because the camera answers one at a time anyway.
type Device struct {
	Path string
	mu   sync.Mutex
	f    *os.File
}

// Open opens a video node for control queries (it never streams).
func Open(path string) (*Device, error) {
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return &Device{Path: path, f: f}, nil
}

// Close closes the node.
func (d *Device) Close() error {
	return d.f.Close()
}

func (d *Device) ioctl(req uintptr, arg unsafe.Pointer) error {
	conn, err := d.f.SyscallConn()
	if err != nil {
		return err
	}
	var errno unix.Errno
	if err := conn.Control(func(fd uintptr) {
		for {
			_, _, errno = unix.Syscall(unix.SYS_IOCTL, fd, req, uintptr(arg))
			if errno != unix.EINTR {
				return
			}
		}
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// IsCapture reports whether the node captures video (the camera's other
// node carries metadata, which does not answer control queries).
func (d *Device) IsCapture() (bool, string, error) {
	var c v4l2Capability
	d.mu.Lock()
	err := d.ioctl(vidiocQueryCap, unsafe.Pointer(&c))
	d.mu.Unlock()
	if err != nil {
		return false, "", err
	}
	return c.deviceCaps&capVideoCapture != 0, cString(c.card[:]), nil
}

// XUQuery sends one extension unit request. data is the payload buffer:
// filled in by GET requests, sent by SET_CUR.
func (d *Device) XUQuery(unit, selector, query uint8, data []byte) error {
	if len(data) == 0 || len(data) > 0xffff {
		return fmt.Errorf("uvc: bad payload size %d", len(data))
	}
	q := uvcXUQuery{unit: unit, selector: selector, query: query, size: uint16(len(data)), data: uintptr(unsafe.Pointer(&data[0]))}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.ioctl(uvcIOCCtrlQuery, unsafe.Pointer(&q))
	// data is only referenced through a uintptr during the call.
	runtime.KeepAlive(data)
	if err != nil {
		return &XUError{Unit: unit, Selector: selector, Query: query, Err: err}
	}
	return nil
}

// XUError is a failed extension unit request.
type XUError struct {
	Unit, Selector, Query uint8
	Err                   error
}

func (e *XUError) Error() string {
	return fmt.Sprintf("uvc: unit %d selector 0x%02x query 0x%02x: %v", e.Unit, e.Selector, e.Query, e.Err)
}

func (e *XUError) Unwrap() error { return e.Err }

// XULen is the payload size of a selector (GET_LEN).
func (d *Device) XULen(unit, selector uint8) (int, error) {
	var b [2]byte
	if err := d.XUQuery(unit, selector, QueryGetLen, b[:]); err != nil {
		return 0, err
	}
	n := int(b[0]) | int(b[1])<<8
	if n == 0 {
		return 0, fmt.Errorf("uvc: unit %d selector 0x%02x has no payload", unit, selector)
	}
	return n, nil
}

// XUGet reads a selector's current value at its full length.
func (d *Device) XUGet(unit, selector uint8) ([]byte, error) {
	return d.XUGetQuery(unit, selector, QueryGetCur)
}

// XUGetQuery reads a selector with a GET request (GET_CUR, GET_MIN, …).
func (d *Device) XUGetQuery(unit, selector, query uint8) ([]byte, error) {
	n, err := d.XULen(unit, selector)
	if err != nil {
		return nil, err
	}
	b := make([]byte, n)
	if err := d.XUQuery(unit, selector, query, b); err != nil {
		return nil, err
	}
	return b, nil
}

// XUSet writes a selector. data must be the selector's full length.
func (d *Device) XUSet(unit, selector uint8, data []byte) error {
	return d.XUQuery(unit, selector, QuerySetCur, data)
}

// Control is a V4L2 control's description.
type Control struct {
	ID       uint32
	Type     uint32
	Name     string
	Min      int32
	Max      int32
	Step     int32
	Default  int32
	Flags    uint32
	Menu     map[int32]string
	Inactive bool
}

// ErrNoControl means the node has no such control.
var ErrNoControl = errors.New("uvc: no such control")

// QueryControl describes a V4L2 control.
func (d *Device) QueryControl(id uint32) (Control, error) {
	q := v4l2QueryCtrl{id: id}
	d.mu.Lock()
	err := d.ioctl(vidiocQueryCtrl, unsafe.Pointer(&q))
	d.mu.Unlock()
	if errors.Is(err, unix.EINVAL) {
		return Control{}, ErrNoControl
	}
	if err != nil {
		return Control{}, err
	}
	if q.flags&CtrlFlagDisabled != 0 {
		return Control{}, ErrNoControl
	}
	c := Control{
		ID: q.id, Type: q.typ, Name: cString(q.name[:]),
		Min: q.minimum, Max: q.maximum, Step: q.step, Default: q.defaultValue,
		Flags: q.flags, Inactive: q.flags&CtrlFlagInactive != 0,
	}
	if c.Type == CtrlTypeMenu {
		c.Menu = map[int32]string{}
		for i := c.Min; i <= c.Max; i++ {
			m := v4l2QueryMenu{id: id, index: uint32(i)}
			d.mu.Lock()
			err := d.ioctl(vidiocQueryMenu, unsafe.Pointer(&m))
			d.mu.Unlock()
			if err == nil {
				c.Menu[i] = cString(m.name[:])
			}
		}
	}
	return c, nil
}

// GetControl reads a V4L2 control.
func (d *Device) GetControl(id uint32) (int32, error) {
	c := v4l2Control{id: id}
	d.mu.Lock()
	err := d.ioctl(vidiocGCtrl, unsafe.Pointer(&c))
	d.mu.Unlock()
	if err != nil {
		return 0, fmt.Errorf("uvc: get control 0x%08x: %w", id, err)
	}
	return c.value, nil
}

// SetControl writes a V4L2 control.
func (d *Device) SetControl(id uint32, value int32) error {
	c := v4l2Control{id: id, value: value}
	d.mu.Lock()
	err := d.ioctl(vidiocSCtrl, unsafe.Pointer(&c))
	d.mu.Unlock()
	if err != nil {
		return fmt.Errorf("uvc: set control 0x%08x: %w", id, err)
	}
	return nil
}

func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// Snap clamps v into the control's range and rounds it to its step.
func (c Control) Snap(v int32) int32 {
	if c.Type == CtrlTypeBoolean {
		if v != 0 {
			return 1
		}
		return 0
	}
	if c.Max < c.Min {
		return v
	}
	v = min(max(v, c.Min), c.Max)
	if c.Step > 1 {
		off := int64(v) - int64(c.Min)
		off = (off + int64(c.Step)/2) / int64(c.Step) * int64(c.Step)
		v = int32(min(int64(c.Min)+off, int64(c.Max)))
	}
	return v
}
