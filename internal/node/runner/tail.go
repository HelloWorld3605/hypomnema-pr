package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// tail reads the journal from the saved offset until the worker exits, or
// until it is released: a canceled reader reports nothing more. An exit
// record that is not confirmed ends nothing: the reader keeps the worker and
// watches the record until a confirmed one replaces it (N1 of the joint
// design for issues #1546 and #1548).
func (s *Supervisor) tail(ctx context.Context, w *Worker) {
	defer close(w.done)

	offset, _ := readCheckpoint(w.dir)
	poller, polls := w.turn.(turnPoller)

	for {
		n, err := readFrom(ctx, w, offset, polls)
		offset += n

		if n > 0 {
			writeCheckpoint(w.dir, offset, w.turn.State())
		}
		s.relay(ctx, w)
		s.relayPublish(ctx, w)

		if err != nil {
			s.Logger.WarnContext(ctx, "reading a worker's journal",
				slog.String("event", "node.journal_failed"), slog.String("dispatch_id", w.id),
				slog.String("error", err.Error()))
		}

		if n == 0 && ctx.Err() == nil {
			exit, done, _ := shim.ReadExit(w.dir)
			if done {
				// Read once more: the last lines may have landed with the exit.
				if more, _ := readFrom(ctx, w, offset, polls); more > 0 {
					offset += more
					writeCheckpoint(w.dir, offset, w.turn.State())

					continue
				}

				if exit.Unconfirmed {
					w.confirm()
				} else {
					// A question asked just before the exit is still relayed.
					s.relay(ctx, w)
					s.ended(ctx, w, exit)

					return
				}
			}
		}
		s.watchScope(ctx, w)

		forceStopping := false
		if polls && ctx.Err() == nil {
			changed, reason := poller.Poll(ctx, w, n == 0 && err == nil)
			if changed {
				writeCheckpoint(w.dir, offset, w.turn.State())
			}
			// The turn's kill is asked once; a stop whose end is not confirmed is retried only when one is asked.
			if reason != "" && !w.isConfirming() {
				forceStopping = true
				w.Report(ctx, s.stopShim(ctx, w, reason))
				w.confirm()
			}
		}
		// A shim found dead is stopped once: its exit record, the shim's own or what the stop proved, is read next;
		// with none, the worker's end is unconfirmed (C6 of the joint design for issues #1546 and #1548). No exit is
		// made up while a process of the worker may live.
		if !forceStopping && n == 0 && ctx.Err() == nil && !w.isConfirming() {
			if gone, why := shimGone(w); gone {
				w.Report(ctx, s.stopShim(ctx, w, why))
				w.confirm()

				continue
			}
		}

		if polls && n > 0 && ctx.Err() == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pollEvery):
		}
	}
}

// shimGone says whether the worker's shim is dead, or, for an adopted worker
// whose shim had written no PID file, has not written one within socketWait.
func shimGone(w *Worker) (bool, string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.pid == 0 && !w.shimBy.IsZero() {
		if pid, err := shim.PID(w.dir); err == nil {
			w.pid = pid
		} else if time.Now().After(w.shimBy) {
			return true, "the shim did not start"
		}
	}

	return w.pid > 0 && !shim.Alive(w.pid), "the shim died"
}

// readFrom hands every complete line after offset to the turn and returns
// how many bytes it consumed; a released worker's turn is handed no more.
func readFrom(ctx context.Context, w *Worker, offset int64, batch bool) (int64, error) {
	path := filepath.Join(w.dir, shim.JournalFile)

	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}

	if err != nil {
		return 0, err
	}

	if info.Size() <= offset {
		return 0, nil
	}

	f, err := os.Open(path) //nolint:gosec // the runner's own directory
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}

	if err != nil {
		return 0, err
	}
	defer f.Close() //nolint:errcheck // read only

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 0, err
	}

	br := bufio.NewReaderSize(f, 64<<10)

	var n int64

	for count := 0; (!batch || count < 128) && ctx.Err() == nil; count++ {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// A partial line waits for the rest.
			return n, nil
		}

		if err != nil {
			return n, err
		}

		n += int64(len(line))

		w.turn.Line(ctx, w, line)
		if w.onLine != nil {
			w.onLine(ctx, w, line)
		}
	}

	return n, nil
}

// initLoopGuard attaches a per-turn LoopGuard and, when a transcript Decoder is registered for format,
// wires journal-line observation onto w (issue #1989).
func (s *Supervisor) initLoopGuard(w *Worker, format string) {
	w.loopMu.Lock()
	if w.loopGuard == nil {
		w.loopGuard = NewLoopGuard(s.LoopGuard)
	}
	w.loopMu.Unlock()

	if s.Decoders == nil || format == "" {
		return
	}
	fn := s.Decoders[format]
	if fn == nil {
		return
	}
	w.decoder = fn()
	w.onLine = s.observeJournalLine
}

// resetLoopGuard clears w's per-turn tool-loop state after a live steered message is accepted.
func (w *Worker) resetLoopGuard() {
	w.loopMu.Lock()
	if w.loopGuard != nil {
		w.loopGuard.Reset()
	}
	w.loopMu.Unlock()
}

// observeJournalLine decodes one journal line into normalized transcript items and feeds them to w's
// per-turn LoopGuard (issue #1989).
func (s *Supervisor) observeJournalLine(ctx context.Context, w *Worker, line []byte) {
	if w.decoder == nil {
		return
	}

	for _, item := range w.decoder.Line(line) {
		w.loopMu.Lock()
		guard := w.loopGuard
		var decision LoopDecision
		if guard != nil {
			decision = guard.ObserveItem(item)
		}
		w.loopMu.Unlock()

		switch decision.Action {
		case LoopActionAllow:
			continue
		case LoopActionWarn:
			if s.Logger != nil {
				s.Logger.WarnContext(ctx, "detected a repetitive tool-call pattern",
					slog.String("event", "node.tool_loop_warn"), slog.String("dispatch_id", w.id),
					slog.String("code", decision.Code), slog.String("tool", decision.Tool),
					slog.Int("count", decision.Count))
			}
			if s.OnLoopNotice != nil {
				s.OnLoopNotice(w.id, decision.Notice())
			}
		case LoopActionHalt:
			w.mu.Lock()
			already := w.loopHalted != "" || w.stopping
			if !already {
				w.loopHalted = decision.Message
			}
			confirming := w.confirming
			w.mu.Unlock()

			if already {
				return
			}
			if s.Logger != nil {
				s.Logger.WarnContext(ctx, "stopping a worker caught in a tool-call loop",
					slog.String("event", "node.tool_loop_halt"), slog.String("dispatch_id", w.id),
					slog.String("code", decision.Code), slog.String("tool", decision.Tool),
					slog.Int("count", decision.Count))
			}
			if s.OnLoopNotice != nil {
				s.OnLoopNotice(w.id, decision.Notice())
			}
			if !confirming {
				w.Report(ctx, s.stopShim(ctx, w, decision.Message))
				w.confirm()
			}
			return
		}
	}
}

// checkpoint is how far the journal was read and the turn's state after
// those lines, in one file renamed into place, so that a restart sees both or
// neither. The state is kept, not replayed from the journal: Orca records a
// session's provider id on its persisted record when it learns it, and
// Omnara keeps a process's phase and reports in its state store.
type checkpoint struct {
	Offset int64           `json:"offset"`
	Turn   json.RawMessage `json:"turn,omitempty"`
}

// readCheckpoint reads the offset file's checkpoint.
func readCheckpoint(dir string) (int64, []byte) {
	raw, err := os.ReadFile(filepath.Join(dir, offsetFile)) //nolint:gosec // the runner's own directory
	if err != nil {
		return 0, nil
	}

	var c checkpoint
	if json.Unmarshal(raw, &c) != nil {
		return 0, nil
	}

	return c.Offset, c.Turn
}

func writeCheckpoint(dir string, n int64, state []byte) {
	c := checkpoint{Offset: n}
	if json.Valid(state) {
		c.Turn = state
	}

	raw, err := json.Marshal(c)
	if err != nil {
		return
	}

	tmp := filepath.Join(dir, offsetFile+".tmp")
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, offsetFile))
	}
}
