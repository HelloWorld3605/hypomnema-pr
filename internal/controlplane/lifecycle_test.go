package controlplane

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLifecycleRunnerWaitsForAllLoopsOnStop(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	ctx, bg := newLifecycleRunner(t.Context(), logger)

	var exited atomic.Int32

	started := make(chan struct{}, 2)
	release := make(chan struct{})

	for _, name := range []string{"loop-a", "loop-b"} {
		bg.Go(ctx, name, func(c context.Context) {
			started <- struct{}{}

			<-c.Done()
			<-release

			exited.Add(1)
		})
	}

	<-started
	<-started

	stopped := make(chan struct{})

	go func() {
		bg.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
		t.Fatal("Stop returned before loops exited")
	case <-time.After(30 * time.Millisecond):
	}

	close(release)

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after loops exited")
	}

	assert.Equal(t, int32(2), exited.Load())
}

func TestLifecycleRunnerGoFatalCancelsWithCause(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	ctx, bg := newLifecycleRunner(t.Context(), logger)

	sentinel := errors.New("boom")
	siblingCanceled := make(chan struct{})

	bg.Go(ctx, "sibling", func(c context.Context) {
		<-c.Done()
		close(siblingCanceled)
	})

	bg.GoFatal(ctx, "scheduler", func(context.Context) error {
		return sentinel
	})

	select {
	case <-siblingCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("sibling loop was not canceled by GoFatal")
	}

	bg.Stop()

	cause := context.Cause(ctx)
	require.ErrorIs(t, cause, sentinel)
	assert.ErrorContains(t, cause, "scheduler")
}

func TestLifecycleRunnerTrackWaitsForDoneChan(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	_, bg := newLifecycleRunner(t.Context(), logger)

	bg.Track(nil)

	done := make(chan struct{})
	bg.Track(done)

	stopped := make(chan struct{})

	go func() {
		bg.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
		t.Fatal("Stop returned before tracked channel closed")
	case <-time.After(30 * time.Millisecond):
	}

	close(done)

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after tracked channel closed")
	}
}

func TestLifecycleRunnerStopIsIdempotent(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	ctx, bg := newLifecycleRunner(t.Context(), logger)

	bg.Go(ctx, "noop", func(c context.Context) {
		<-c.Done()
	})

	bg.Stop()
	bg.Stop()
}
