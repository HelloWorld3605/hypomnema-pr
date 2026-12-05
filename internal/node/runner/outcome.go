package runner

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// ended reports the outcome once the worker exited. An exit that is not
// confirmed reports nothing and keeps the worker (N1 of the joint design for
// issues #1546 and #1548).
func (s *Supervisor) ended(ctx context.Context, w *Worker, exit shim.Exit) {
	if exit.Unconfirmed {
		return
	}

	// What is left in the verified scope is killed once the end is reported (issue #1705, D2a); an adopted worker's
	// scope is the one its holder is in, which the holder keeps until the cleanup proves it (I4).
	held, holder := s.heldScope(w)
	defer s.emptyAfterEnd(ctx, w, held, holder)

	// Marked before the worker is forgotten, so no look finds it neither followed nor being emptied.
	s.setEmptying(w, true)
	s.forget(w)

	postCheckpoint := s.captureTurnCheckpoint(ctx, w.id, w.offer, "post")

	w.mu.Lock()
	stopping := w.stopping
	w.mu.Unlock()

	started := w.started
	res := w.turn.Result()

	code := exit.Code
	ex := nodeproto.Exit{Kind: "exited", Code: &code, Signal: exit.Signal}

	if exit.Signal != "" {
		ex = nodeproto.Exit{Kind: "signaled", Signal: exit.Signal}
	}

	// A process of the worker the kernel killed for memory makes the exit's reason oom_killed, whichever process
	// it was, as containerd says OOMKilled for a container whose child was (internal/cri/server/events.go:197-200).
	// The count is the shim's, read in its scope as it exited, or what the Supervisor read of the scope while the
	// worker ran, for a shim that could not count it (one an earlier daemon started, one the kernel killed).
	kills := max(exit.OOMKills, s.scopeKills(w))
	if kills > 0 && !stopping {
		ex.Reason = nodeproto.ExitOOMKilled
		s.endedForMemory(ctx, w, started, oomSummary(kills), ex, res, postCheckpoint)

		return
	}

	w.mu.Lock()
	uncontained := w.uncontained
	w.mu.Unlock()

	if uncontained != "" && !stopping {
		s.endedUncontained(ctx, w, started, uncontained, ex, res, postCheckpoint)

		return
	}

	w.mu.Lock()
	loopHalted := w.loopHalted
	w.mu.Unlock()

	if loopHalted != "" && !stopping {
		s.endedForToolLoop(ctx, w, started, loopHalted, ex, res, postCheckpoint)

		return
	}

	if stopping {
		w.Report(ctx, w.r.Stopped(ctx, postCheckpoint))

		return
	}

	final, finished, err := bridge.Finished(bridge.Dir(w.dir))
	if err != nil {
		w.Report(ctx, err)
	}

	// A worker whose start the control plane may not have heard says it again before its result: an adopted one, or
	// one whose CLI said it started but whose start report could not be queued (issue #1547). If it still cannot be,
	// the worker ends start_failed with the reason, the one outcome a Dispatch still starting admits, rather than a
	// result the control plane refuses while the Task waits on it.
	unqueued := w.adopted || w.startFailure != ""
	if unqueued && !started && (finished || res.Done) {
		w.Started(ctx, "")
		started = w.started
	}

	switch {
	case !started && (!res.Done || unqueued):
		summary := FirstLine(w.startFailure, res.Failure, exit.Error, stderr(w.dir))
		w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
			Class: "start_failed", Summary: summary, Exit: ex, Checkpoint: postCheckpoint,
		}))
	case finished:
		w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
			Summary: final.Summary, Evidence: final.Evidence, Gate: final.Gate, Exit: ex, Usage: res.Usage,
			Checkpoint: postCheckpoint,
		}))
	case !res.Done && res.Failure == "":
		// No result and nothing said: the outcome is unknown.
		w.Report(ctx, w.r.Exited(ctx, postCheckpoint))
	default:
		out := w.turn.Outcome(ex)
		out.Checkpoint = postCheckpoint
		w.Report(ctx, w.r.Finished(ctx, out))
	}
}

// endedForMemory ends a worker one of whose processes the kernel killed for memory the same way whenever it
// happened (issue #1313, review round 1): it failed (worker_error), as Kubernetes takes an OOMKilled container for
// a failure even when it exited 0 (pkg/kubelet/kuberuntime/helpers.go:170-177). The kill comes first in the summary,
// then what the worker said, its finish report's summary and evidence included. A worker killed before its CLI said
// it started did run: it is reported started first, so it does not end as a start that failed.
func (s *Supervisor) endedForMemory(ctx context.Context, w *Worker, started bool, oom string, ex nodeproto.Exit,
	res Result, postCP *nodeproto.Checkpoint,
) {
	// An adopted worker counts as started on the node, but the control plane may not have been told: an earlier
	// daemon may have ended before its started report went (review round 2). It is said again; a control plane
	// that knows already refuses it, which changes nothing.
	switch {
	case !started:
		w.Started(ctx, "")
	case w.adopted:
		w.Report(ctx, w.r.Started(ctx, "shim:"+strconv.Itoa(w.shimPID()), "", w.preCheckpoint))
	}

	f := nodeproto.Finished{Class: "worker_error", Exit: ex, Usage: res.Usage, Checkpoint: postCP}
	said := res.Failure

	final, finished, err := bridge.Finished(bridge.Dir(w.dir))
	if err != nil {
		w.Report(ctx, err)
	}

	if finished {
		said, f.Evidence = final.Summary, final.Evidence
		if final.Gate != nil {
			said = strings.TrimSpace(said + "\n\nIt ended to ask: " + final.Gate.Text)
		}
	}

	f.Summary = withOOM(oom, said)
	w.Report(ctx, w.r.Finished(ctx, f))
}

// endedUncontained ends an adopted worker the Supervisor stopped because it could not put it in its scope of the
// workers' slice (review round 3): it failed, and says why. As after a kill for memory, the control plane is told it
// started first, which it refuses when it knew.
func (s *Supervisor) endedUncontained(ctx context.Context, w *Worker, started bool, why string, ex nodeproto.Exit,
	res Result, postCP *nodeproto.Checkpoint,
) {
	switch {
	case !started:
		w.Started(ctx, "")
	case w.adopted:
		w.Report(ctx, w.r.Started(ctx, "shim:"+strconv.Itoa(w.shimPID()), "", w.preCheckpoint))
	}

	w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
		Class: "worker_error", Exit: ex, Usage: res.Usage, Checkpoint: postCP,
		Summary: "the worker could not be moved into " + nodeproto.WorkerSlice + ": " + why,
	}))
}

// endedForToolLoop reports a worker halted by the live tool-loop guard as worker_error with the
// explicit loop reason (issue #1989), mirroring endedForMemory and endedUncontained.
func (s *Supervisor) endedForToolLoop(ctx context.Context, w *Worker, started bool, why string, ex nodeproto.Exit,
	res Result, postCP *nodeproto.Checkpoint,
) {
	switch {
	case !started:
		w.Started(ctx, "")
	case w.adopted:
		w.Report(ctx, w.r.Started(ctx, "shim:"+strconv.Itoa(w.shimPID()), "", w.preCheckpoint))
	}

	w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
		Class: "worker_error", Exit: ex, Usage: res.Usage, Summary: why, Checkpoint: postCP,
	}))
}

// oomSummary names a kill for memory in a Dispatch's result (issue #1313).
func oomSummary(kills int64) string {
	what := "a process"
	if kills > 1 {
		what = strconv.FormatInt(kills, 10) + " processes"
	}

	return nodeproto.ExitOOMKilled + ": the kernel killed " + what + " of this worker for memory, at the limit of " +
		"the node's workers (" + nodeproto.WorkerSlice + ") or of its profile's limits.memory"
}

// withOOM is the summary of a worker killed for memory: the kill, then what was said besides, if anything.
func withOOM(oom, said string) string {
	if oom == "" {
		return said
	}

	if said = strings.TrimSpace(said); said == "" {
		return oom
	}

	return oom + "\n\n" + said
}

const maxStderrBytes = 64 << 10

func stderr(dir string) string {
	f, err := os.Open(filepath.Join(dir, shim.StderrFile)) //nolint:gosec // the runner's own directory
	if err != nil {
		return ""
	}
	defer f.Close() //nolint:errcheck // read only

	if info, err := f.Stat(); err == nil && info.Size() > maxStderrBytes {
		if _, err := f.Seek(info.Size()-maxStderrBytes, io.SeekStart); err != nil {
			return ""
		}
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxStderrBytes))
	if err != nil {
		return ""
	}

	return string(raw)
}

// FirstLine is the first line of the first value that has one.
func FirstLine(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			line, _, _ := strings.Cut(v, "\n")

			return line
		}
	}

	return "the worker did not start"
}
