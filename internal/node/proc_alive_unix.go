//go:build unix

package node

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid exists (Omnara internal/omnarad/service_launchd.go:418-424).
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}

	err := syscall.Kill(pid, 0)

	return err == nil || errors.Is(err, syscall.EPERM)
}
