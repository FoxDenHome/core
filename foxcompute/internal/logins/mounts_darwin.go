package logins

import "syscall"

// mounts asks the kernel. The text of mount can't be taken apart safely, as the paths in it can have newlines.
func mounts() ([]mount, error) {
	const noWait = 2 // MNT_NOWAIT: a file server that is gone must not hold this up
	n, err := syscall.Getfsstat(nil, noWait)
	if err != nil {
		return nil, err
	}
	buf := make([]syscall.Statfs_t, n+16)
	if n, err = syscall.Getfsstat(buf, noWait); err != nil {
		return nil, err
	}
	out := make([]mount, 0, n)
	for _, m := range buf[:n] {
		out = append(out, mount{owner: int(m.Owner), volume: m.Fsid.Val[0], device: text(m.Mntfromname[:]), path: text(m.Mntonname[:])})
	}
	return out, nil
}

func text(chars []int8) string {
	var b []byte
	for _, c := range chars {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b)
}

func forceUnmount(path string) error {
	const force = 0x80000 // MNT_FORCE
	return syscall.Unmount(path, force)
}

// volumeAt is the volume a path is on, and who mounted it.
func volumeAt(path string) (owner int, volume int32, err error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, 0, err
	}
	return int(s.Owner), s.Fsid.Val[0], nil
}
