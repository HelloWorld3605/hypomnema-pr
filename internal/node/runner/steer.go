package runner

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Steer enqueues a live message for a running worker in strict arrival FIFO order
// and drains it asynchronously, sending a durable MessageAck (or fallback ack when
// the runtime cannot steer mid-turn). Redeliveries of an already-handled message
// id are ignored (issue #688).
func (s *Supervisor) Steer(id string, m nodeproto.SteerMessage) {
	w := s.get(id)
	if w == nil || m.ID == "" {
		return
	}

	w.mu.Lock()
	notReady := w.stopping || w.confirming
	w.mu.Unlock()
	if notReady {
		return
	}

	w.steerMu.Lock()
	if w.steered == nil {
		w.steered = map[string]bool{}
	}
	if w.steered[m.ID] {
		w.steerMu.Unlock()
		return
	}
	w.steered[m.ID] = true
	w.steerQueue = append(w.steerQueue, m)
	startDrainer := !w.steerDraining
	if startDrainer {
		w.steerDraining = true
	}
	w.steerMu.Unlock()

	if startDrainer {
		go s.drainSteers(id, w)
	}
}

func (s *Supervisor) drainSteers(id string, w *Worker) {
	ctx := context.Background()

	for {
		w.steerMu.Lock()
		if len(w.steerQueue) == 0 {
			w.steerDraining = false
			w.steerMu.Unlock()
			return
		}
		m := w.steerQueue[0]
		w.steerQueue = w.steerQueue[1:]
		w.steerMu.Unlock()

		if s.get(id) != w {
			w.steerMu.Lock()
			w.steerDraining = false
			w.steerMu.Unlock()
			return
		}

		steerer, ok := w.turn.(TurnSteerer)
		if !ok {
			w.Report(ctx, w.r.MessageAcked(ctx, nodeproto.MessageAck{
				MessageID: m.ID, Fallback: true, Reason: "runtime does not support active steering",
			}))
			continue
		}

		accepted, reason := steerer.Steer(ctx, w, m)
		if accepted {
			// Committed owner input resets the per-turn tool-loop streak (openclaw tool-repeat-guard.ts:7, 32-35).
			w.resetLoopGuard()
			w.Report(ctx, w.r.MessageAcked(ctx, nodeproto.MessageAck{MessageID: m.ID}))
			continue
		}

		w.Report(ctx, w.r.MessageAcked(ctx, nodeproto.MessageAck{
			MessageID: m.ID, Fallback: true, Reason: reason,
		}))
	}
}
