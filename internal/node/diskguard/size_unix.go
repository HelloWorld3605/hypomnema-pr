//go:build linux || darwin

package diskguard

import (
	"os"
	"syscall"
)

// allocated is what an entry takes on disk, its 512-byte blocks as du counts them.
func allocated(info os.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Blocks * 512
	}
	return info.Size()
}
