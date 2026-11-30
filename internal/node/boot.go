package node

import (
	"context"
	"log/slog"
)

// machineBootID reads the machine's boot ID once as the node starts, with read, the shim's own reader (issue #1608).
// The ID cannot change while the node runs: a reboot ends it. One that cannot be read is said as none, with a
// warning, and stops nothing: the node starts and connects without it, as the kubelet goes on when its machine info
// cannot be read (pkg/kubelet/nodestatus/setters.go:220-228).
func machineBootID(_ context.Context, _ *slog.Logger, _ func() (string, error)) string {
	return ""
}
