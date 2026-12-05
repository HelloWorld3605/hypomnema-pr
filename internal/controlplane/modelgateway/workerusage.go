package modelgateway

import (
	"context"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// UsageSource says who reported a usage row (issue #2118). A stub until the implementation.
type UsageSource string

const (
	UsageSourceGateway UsageSource = "gateway"
	UsageSourceWorker  UsageSource = "worker"
)

// WorkerTurn is a turn of a worker that calls its model from its node (issue #2118).
type WorkerTurn struct {
	Turn          int
	At            time.Time
	Duration      time.Duration
	Provider      string
	UpstreamModel string
	AccountID     string
	Usage         nodeproto.Usage
}

// RecordWorkerTurn is a stub until issue #2118's implementation: it records nothing.
func (s *Service) RecordWorkerTurn(context.Context, string, WorkerTurn) error { return nil }
