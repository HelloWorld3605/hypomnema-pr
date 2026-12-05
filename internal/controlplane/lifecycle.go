package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
)

// lifecycleRunner tracks the control plane's background goroutines so shutdown
// cancels their shared context and waits for every loop to exit before closing
// the database (From: .tmp/gitea/modules/graceful/manager.go
// RunWithShutdownContext, .tmp/tailscale/util/goroutines/tracker.go Tracker.Go,
// .tmp/coder/cli/server.go WaitGroup).
type lifecycleRunner struct {
	cancel context.CancelCauseFunc
	logger *slog.Logger
	wg     sync.WaitGroup
}

func newLifecycleRunner(ctx context.Context, logger *slog.Logger) (context.Context, *lifecycleRunner) {
	runCtx, cancel := context.WithCancelCause(ctx)

	return runCtx, &lifecycleRunner{
		cancel: cancel,
		logger: logger,
	}
}

// Go starts a named background loop bound to ctx.
func (r *lifecycleRunner) Go(ctx context.Context, _ string, fn func(context.Context)) {
	r.wg.Add(1)

	go func() {
		defer r.wg.Done()

		fn(ctx)
	}()
}

// GoFatal starts a named background loop whose non-nil error logs and cancels
// the runner's context with that cause (stopping the control plane).
func (r *lifecycleRunner) GoFatal(ctx context.Context, name string, fn func(context.Context) error) {
	r.wg.Add(1)

	go func() {
		defer r.wg.Done()

		if err := fn(ctx); err != nil {
			if r.logger != nil {
				r.logger.ErrorContext(ctx, name+" stopped",
					slog.String("event", "controlplane.loop_failed"),
					slog.String("loop", name),
					slog.String("error", err.Error()))
			}

			r.cancel(fmt.Errorf("%s: %w", name, err))
		}
	}()
}

// Track registers an already-started background loop's completion channel so
// Stop waits until it closes.
func (r *lifecycleRunner) Track(done <-chan struct{}) {
	if done == nil {
		return
	}

	r.wg.Add(1)

	go func() {
		defer r.wg.Done()

		<-done
	}()
}

// Stop cancels the runner's context (if not already canceled) and waits for all
// tracked goroutines to exit. Safe to call more than once.
func (r *lifecycleRunner) Stop() {
	r.cancel(nil)
	r.wg.Wait()
}
