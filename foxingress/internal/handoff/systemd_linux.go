//go:build linux

package handoff

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// firstFD is the first descriptor systemd passes (SD_LISTEN_FDS_START)
	firstFD = 3

	// fdName is what our descriptor in the store is called
	fdName = "foxingress"

	// maxFDsPerMessage is below the kernel's limit of 253 (SCM_MAX_FD)
	maxFDsPerMessage = 200

	barrierTimeout = 5 * time.Second
)

// Available tells if there is a service manager to hand sockets to.
func Available() bool {
	return os.Getenv("NOTIFY_SOCKET") != ""
}

// Ready tells the service manager that we're up (Type=notify).
func Ready() error {
	if !Available() {
		return nil
	}
	return notify("READY=1")
}

// notify sends a message to the service manager. net.UnixConn can't send
// descriptors on a connected datagram socket, so this is a plain one.
func notify(message string, files ...*os.File) error {
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return os.NewSyscallError("socket", err)
	}
	defer func() {
		_ = syscall.Close(fd)
	}()

	// An abstract address starts with @, which SockaddrUnix understands
	addr := &syscall.SockaddrUnix{Name: os.Getenv("NOTIFY_SOCKET")}
	return sendFiles(fd, []byte(message), files, addr, 0)
}

func sendFiles(fd int, message []byte, files []*os.File, to syscall.Sockaddr, flags int) error {
	var rights []byte
	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, f := range files {
			fds[i] = int(f.Fd())
		}
		rights = syscall.UnixRights(fds...)
	}
	for {
		err := syscall.Sendmsg(fd, message, rights, to, flags)
		if err != syscall.EINTR {
			runtime.KeepAlive(files)
			return os.NewSyscallError("sendmsg", err)
		}
	}
}

// barrier waits until the service manager has processed all we sent before.
// It can't tell whose messages are from a process that is gone already.
func barrier() error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() {
		_ = r.Close()
	}()

	err = notify("BARRIER=1", w)
	_ = w.Close()
	if err != nil {
		return err
	}

	// It closes its copy of the pipe's other end once it gets to it
	if err := r.SetReadDeadline(time.Now().Add(barrierTimeout)); err != nil {
		return err
	}
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("waiting for the service manager: %w", err)
	}
	return nil
}

// Store hands the state to the service manager. The process should exit
// afterwards.
func Store(s *State) error {
	s.Version = stateVersion
	s.NetNS = netNS()
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}

	stateFile, err := anonymousFile()
	if err != nil {
		return err
	}
	defer func() {
		_ = stateFile.Close()
	}()
	if _, err := stateFile.Write(data); err != nil {
		return err
	}

	files := []*os.File{stateFile}
	for _, l := range s.Listeners {
		for _, socket := range l.sockets() {
			files = append(files, socket.file)
		}
	}

	// systemd compares every descriptor it gets with all it has, which for
	// thousands of them keeps it busy for seconds. So it only gets one: a Unix
	// socket whose receive queue holds the others.
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return os.NewSyscallError("socketpair", err)
	}
	queue := os.NewFile(uintptr(pair[0]), "handoff")
	defer func() {
		_ = queue.Close()
	}()
	err = enqueue(pair[1], files)
	_ = syscall.Close(pair[1])
	if err != nil {
		return err
	}

	// FDPOLL=0, or it drops the socket right away, as its other end is closed
	if err := notify("FDSTORE=1\nFDPOLL=0\nFDNAME="+fdName, queue); err != nil {
		return err
	}
	return barrier()
}

// anonymousFile returns a file without a name. It is in memory, unless a
// seccomp filter forbids that, as the one of our CI runners does.
func anonymousFile() (*os.File, error) {
	fd, err := unix.MemfdCreate("foxingress-state", unix.MFD_CLOEXEC)
	if err == nil {
		return os.NewFile(uintptr(fd), "foxingress-state"), nil
	}

	file, tempErr := os.CreateTemp("", "foxingress-state")
	if tempErr != nil {
		return nil, errors.Join(os.NewSyscallError("memfd_create", err), tempErr)
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// enqueue sends files into a socket, without waiting for them to be received.
func enqueue(fd int, files []*os.File) error {
	for len(files) > 0 {
		n := min(len(files), maxFDsPerMessage)
		if err := sendFiles(fd, []byte{0}, files[:n], nil, syscall.MSG_DONTWAIT); err != nil {
			return err
		}
		files = files[n:]
	}
	return nil
}

// dequeue receives what enqueue sent into the other end of the socket.
func dequeue(fd int) (files []*os.File, err error) {
	data := make([]byte, 1)
	oob := make([]byte, syscall.CmsgSpace(maxFDsPerMessage*4))
	for {
		n, oobn, flags, _, err := syscall.Recvmsg(fd, data, oob, syscall.MSG_DONTWAIT|syscall.MSG_CMSG_CLOEXEC)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return files, os.NewSyscallError("recvmsg", err)
		}
		if n == 0 {
			return files, nil
		}

		messages, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			return files, err
		}
		for _, message := range messages {
			fds, err := syscall.ParseUnixRights(&message)
			if err != nil {
				return files, err
			}
			for _, received := range fds {
				files = append(files, os.NewFile(uintptr(received), "handoff"))
			}
		}
		if flags&syscall.MSG_CTRUNC != 0 {
			return files, errors.New("too many descriptors to receive (LimitNOFILE=)")
		}
	}
}

// Receive returns what the previous process handed over, or nil if it didn't.
func Receive() (*State, error) {
	pid, _ := strconv.Atoi(os.Getenv("LISTEN_PID"))
	count, _ := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		_ = os.Unsetenv(name)
	}
	if pid != os.Getpid() || count < 1 {
		return nil, nil
	}

	// The store has to let go of the queue. Doing so first means that if the
	// state makes us crash, the next process starts without it.
	err := notify("FDSTOREREMOVE=1\nFDNAME=" + fdName)
	if err == nil {
		err = barrier()
	}

	// We only ever store one
	var received []*os.File
	for fd := firstFD; fd < firstFD+count; fd++ {
		if err == nil {
			var files []*os.File
			files, err = dequeue(fd)
			received = append(received, files...)
		}
		_ = syscall.Close(fd)
	}

	var data []byte
	sockets := make(map[uint64]*os.File, len(received))
	for _, file := range received {
		inode, isSocket, statErr := statFile(file)
		if statErr == nil && isSocket {
			sockets[inode] = file
			continue
		}
		if err == nil {
			err = statErr
		}
		if err == nil {
			data, err = io.ReadAll(io.NewSectionReader(file, 0, math.MaxInt64))
		}
		_ = file.Close()
	}
	if err != nil {
		for _, file := range sockets {
			_ = file.Close()
		}
		return nil, err
	}
	return decode(data, netNS(), sockets)
}

func netNS() string {
	ns, _ := os.Readlink("/proc/self/ns/net")
	return ns
}

func statFile(file *os.File) (inode uint64, isSocket bool, err error) {
	info, err := file.Stat()
	if err != nil {
		return 0, false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false, fmt.Errorf("unexpected stat type %T", info.Sys())
	}
	return stat.Ino, info.Mode()&os.ModeSocket != 0, nil
}
