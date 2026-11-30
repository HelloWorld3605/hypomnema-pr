//go:build !linux && !darwin

package diskguard

import "os"

func allocated(info os.FileInfo) int64 { return info.Size() }
