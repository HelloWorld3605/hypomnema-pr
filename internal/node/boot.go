package node

import (
	"context"
	"log/slog"
)

// machineBootID reads the machine's boot ID once as the node starts, with read, the shim's own reader (issue #1608).
// The ID cannot change while the node runs: a reboot ends it. One that cannot be read is said as none, with a
// warning, and stops nothing: the node starts and connects without it, as the kubelet goes on when its machine info
// cannot be read (pkg/kubelet/nodestatus/setters.go:220-228).
func machineBootID(ctx context.Context, logger *slog.Logger, read func() (string, error)) string {
	boot, err := read()
	if err != nil {
		logger.WarnContext(ctx, "reading the machine's boot ID", slog.String("event", "node.boot_id_failed"),
			slog.String("error", err.Error()))

		return ""
	}

	return boot
}
