//go:build linux || darwin

package shim

import (
	"os"

	"golang.org/x/sys/unix"
)

// readyBytes is how many bytes the pipe f holds, ready to be read (the FIONREAD ioctl).
func readyBytes(f *os.File) int {
	conn, err := f.SyscallConn()
	if err != nil {
		return 0
	}
	n := 0
	_ = conn.Control(func(fd uintptr) { n, _ = unix.IoctlGetInt(int(fd), fionread) })
	return n
}
