package uvc

import (
	"context"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// v4l2RequestBuffers is struct v4l2_requestbuffers.
type v4l2RequestBuffers struct {
	count        uint32
	typ          uint32
	memory       uint32
	capabilities uint32
	flags        uint8
	reserved     [3]uint8
}

// v4l2Buffer is struct v4l2_buffer (64-bit layout).
type v4l2Buffer struct {
	index     uint32
	typ       uint32
	bytesused uint32
	flags     uint32
	field     uint32
	_         uint32
	timestamp unix.Timeval
	timecode  [16]byte
	sequence  uint32
	memory    uint32
	offset    uint64 // union m: offset / userptr / planes / fd
	length    uint32
	reserved2 uint32
	requestFD int32
	_         uint32
}

const (
	bufTypeVideoCapture = 1
	memoryMMap          = 1
	streamBuffers       = 4
)

var (
	vidiocReqBufs   = iowr('V', 8, unsafe.Sizeof(v4l2RequestBuffers{}))
	vidiocQueryBuf  = iowr('V', 9, unsafe.Sizeof(v4l2Buffer{}))
	vidiocQBuf      = iowr('V', 15, unsafe.Sizeof(v4l2Buffer{}))
	vidiocDQBuf     = iowr('V', 17, unsafe.Sizeof(v4l2Buffer{}))
	vidiocStreamOn  = ioc(iocWrite, 'V', 18, unsafe.Sizeof(int32(0)))
	vidiocStreamOff = ioc(iocWrite, 'V', 19, unsafe.Sizeof(int32(0)))
)

// Debug, when set, is called for every frame Hold receives.
var Debug func(seq, size, flags uint32, revents int16)

// Hold streams from the capture node at path in its current format,
// discarding every frame, until ctx is done. The camera treats this like
// any app using it (some settings only apply while a stream is open).
// ready, if not nil, is called once the first frame arrived.
func Hold(ctx context.Context, path string, ready func()) error {
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	d := &Device{Path: path, f: f}

	req := v4l2RequestBuffers{count: streamBuffers, typ: bufTypeVideoCapture, memory: memoryMMap}
	if err := d.ioctl(vidiocReqBufs, unsafe.Pointer(&req)); err != nil {
		return fmt.Errorf("request buffers: %w", err)
	}
	defer func() {
		free := v4l2RequestBuffers{typ: bufTypeVideoCapture, memory: memoryMMap}
		_ = d.ioctl(vidiocReqBufs, unsafe.Pointer(&free))
	}()
	fd := int(f.Fd())
	for i := uint32(0); i < req.count; i++ {
		b := v4l2Buffer{index: i, typ: bufTypeVideoCapture, memory: memoryMMap}
		if err := d.ioctl(vidiocQueryBuf, unsafe.Pointer(&b)); err != nil {
			return fmt.Errorf("query buffer: %w", err)
		}
		mem, err := unix.Mmap(fd, int64(b.offset), int(b.length), unix.PROT_READ, unix.MAP_SHARED)
		if err != nil {
			return fmt.Errorf("map buffer: %w", err)
		}
		defer unix.Munmap(mem) //nolint:errcheck
		if err := d.ioctl(vidiocQBuf, unsafe.Pointer(&b)); err != nil {
			return fmt.Errorf("queue buffer: %w", err)
		}
	}
	typ := int32(bufTypeVideoCapture)
	if err := d.ioctl(vidiocStreamOn, unsafe.Pointer(&typ)); err != nil {
		return fmt.Errorf("stream on: %w", err)
	}
	defer d.ioctl(vidiocStreamOff, unsafe.Pointer(&typ)) //nolint:errcheck

	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, 200); err != nil && err != unix.EINTR {
			return err
		}
		if fds[0].Revents == 0 {
			continue
		}
		b := v4l2Buffer{typ: bufTypeVideoCapture, memory: memoryMMap}
		if err := d.ioctl(vidiocDQBuf, unsafe.Pointer(&b)); err != nil {
			if err == unix.EAGAIN {
				continue
			}
			return fmt.Errorf("dequeue (poll 0x%x): %w", fds[0].Revents, err)
		}
		if Debug != nil {
			Debug(b.sequence, b.bytesused, b.flags, fds[0].Revents)
		}
		if ready != nil {
			ready()
			ready = nil
		}
		if err := d.ioctl(vidiocQBuf, unsafe.Pointer(&b)); err != nil {
			return fmt.Errorf("requeue: %w", err)
		}
	}
}
