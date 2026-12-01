package platform

import (
	"os"
	"syscall"
)

// WriteExecutable writes an owner-only executable while excluding concurrent forks.
// A fork could otherwise inherit the writable descriptor until exec, and executing
// the file while that descriptor is open would fail with ETXTBSY (golang/go#22315). syscall.ForkLock exists on
// every platform, Windows included, so the node builds for each (issue #1510).
func WriteExecutable(path, body string) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	return os.WriteFile(path, []byte(body), 0o700) //nolint:gosec // G306: an owner-only executable
}
