//go:build unix

package videos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videos/ffmpeg"
	"github.com/kl3inIT/hypomnema/internal/shared/devicetool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// slowTakes reads a take after a delay, as a take whose upload is being checked is read.
type slowTakes struct {
	Takes

	delay time.Duration
}

func (s slowTakes) Get(id string) (devicetool.Take, error) {
	time.Sleep(s.delay)

	return s.Takes.Get(id)
}

// slowFFmpeg is an ffmpeg that writes its pid to pidFile and sleeps. The pid is written beside pidFile and renamed
// to it, so pidFile is never seen empty: `>` makes the file before echo writes, and a test that cancels as soon as
// the file is there could kill the shell in between (issue #1194).
func slowFFmpeg(t *testing.T, r *rig) (pidFile string) {
	t.Helper()

	dir := t.TempDir()
	pidFile = filepath.Join(dir, "pid")
	script := filepath.Join(dir, "ffmpeg")
	sh := "#!/bin/sh\necho $$ > " + pidFile + ".new && mv " + pidFile + ".new " + pidFile + "\nexec sleep 30\n"
	require.NoError(t, platform.WriteExecutable(script, sh))

	r.svc.cfg.Tools = func(context.Context) (ffmpeg.Tools, error) { return ffmpeg.Tools{FFmpeg: script}, nil }
	writeTakeJSON(t, r.takes)

	return pidFile
}

// gone says whether the ffmpeg whose pid is in pidFile has ended.
func gone(t *testing.T, pidFile string) bool {
	t.Helper()

	raw, err := os.ReadFile(pidFile) //nolint:gosec // The test's own file.
	require.NoError(t, err)

	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)

	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// The look sample's limits (issue #908, row 14): one at a time, a wait of PreviewWait before it is refused as
// busy; PreviewTimeout before it is timed out, its ffmpeg killed; no ffmpeg is unavailable; a client that goes away
// leaves no ffmpeg running.
func TestTheLookSampleKeepsItsLimits(t *testing.T) {
	t.Parallel()

	off := false

	t.Run("busy", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.svc.cfg.PreviewWait = 50 * time.Millisecond
		r.svc.preview <- struct{}{}

		_, err := r.svc.Preview(t.Context(), PreviewRequest{Take: takeID})
		require.ErrorIs(t, err, ErrBusy)
	})

	t.Run("busy while the take is read", func(t *testing.T) {
		t.Parallel()

		// The wait is counted from the request's start: reading the take, which may wait for an upload's checks
		// (takes/upload.go), does not add to it (review of #1001).
		r := newRig(t)
		r.svc.cfg.Takes = slowTakes{Takes: r.takes, delay: 400 * time.Millisecond}
		r.svc.cfg.PreviewWait = 50 * time.Millisecond
		r.svc.preview <- struct{}{}

		start := time.Now()
		_, err := r.svc.Preview(t.Context(), PreviewRequest{Take: takeID})
		require.ErrorIs(t, err, ErrBusy)
		assert.Less(t, time.Since(start), 300*time.Millisecond, "busy within the wait, not after the take was read")
	})

	t.Run("ffmpeg being installed", func(t *testing.T) {
		t.Parallel()

		// While the first install downloads, Tools waits for it: the sample does not, and does not hold the
		// sampler meanwhile (review of #1001: it answered 504 after the wait).
		r := newRig(t)
		r.svc.cfg.Tools = func(ctx context.Context) (ffmpeg.Tools, error) { <-ctx.Done(); return ffmpeg.Tools{}, ctx.Err() }
		r.svc.cfg.Ready = func() (ffmpeg.Tools, error) { return ffmpeg.Tools{}, errors.New("not installed yet") }
		r.svc.cfg.PreviewTimeout = time.Second

		start := time.Now()
		_, err := r.svc.Preview(t.Context(), PreviewRequest{Take: takeID})
		require.ErrorIs(t, err, ErrUnavailable)
		assert.Less(t, time.Since(start), 500*time.Millisecond)
		assert.Empty(t, r.svc.preview, "the sampler is free")
	})

	t.Run("no ffmpeg", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.svc.cfg.Tools = func(context.Context) (ffmpeg.Tools, error) { return ffmpeg.Tools{}, errors.New("off") }

		_, err := r.svc.Preview(t.Context(), PreviewRequest{Take: takeID})
		require.ErrorIs(t, err, ErrUnavailable)
	})

	t.Run("too long", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		pidFile := slowFFmpeg(t, r)
		r.svc.cfg.PreviewTimeout = 300 * time.Millisecond

		_, err := r.svc.Preview(t.Context(), PreviewRequest{Take: takeID, Captions: &off})
		require.ErrorIs(t, err, ErrTimedOut)
		assert.True(t, gone(t, pidFile), "its ffmpeg is killed")

		// The next one is made: the slot was given back.
		r.svc.cfg.PreviewWait = 50 * time.Millisecond
		_, err = r.svc.Preview(t.Context(), PreviewRequest{Take: takeID, Captions: &off})
		require.ErrorIs(t, err, ErrTimedOut, "not busy")
	})

	t.Run("client gone", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		pidFile := slowFFmpeg(t, r)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)

		go func() {
			_, err := r.svc.Preview(ctx, PreviewRequest{Take: takeID, Captions: &off})
			done <- err
		}()

		require.Eventually(t, func() bool { _, err := os.Stat(pidFile); return err == nil }, 5*time.Second,
			10*time.Millisecond)
		cancel()

		require.ErrorIs(t, <-done, context.Canceled)
		assert.True(t, gone(t, pidFile), "no ffmpeg is left running")
	})
}
