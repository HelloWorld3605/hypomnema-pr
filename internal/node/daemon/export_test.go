package daemon

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// CleanBatchForTest exposes cleanBatch to external daemon_test integration tests (issue #2112).
func (d *Daemon) CleanBatchForTest(
	ctx context.Context,
	out chan<- nodeproto.Message,
	acks <-chan nodeproto.CleanupAck,
	paths []nodeproto.WorktreePath,
	r *CleanupReport,
	kept map[string]struct{},
) error {
	return d.cleanBatch(ctx, out, acks, paths, r, kept)
}
