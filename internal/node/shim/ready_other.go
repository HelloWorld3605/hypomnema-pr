//go:build !linux && !darwin

package shim

import "os"

// readyBytes is 0 where the node does not read a pipe's size; on Windows a pipe takes no deadline, so the copy never
// needs it.
func readyBytes(*os.File) int { return 0 }
