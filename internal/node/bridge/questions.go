package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	askHoldFile  = "ask-hold"
	detachedKey  = "detached"
	deliveredKey = "delivered"
)

// EnableQuestionParts says the control plane that offered the Dispatch keeps
// a question's several decisions and its options' descriptions (issue
// #1219), so the worker's tools may take them; a control plane of an earlier
// release does not say it, and they take one question only.
func EnableQuestionParts(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(dir, "question-parts"), nil, 0o600)
}

// QuestionPartsEnabled reports whether the worker's tools may take several
// decisions in a question.
func QuestionPartsEnabled(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "question-parts"))

	return err == nil
}

// SetAskHold records the hold limit for a runtime whose MCP client ends tools/call after a fixed deadline (agy's
// 180 s limit; issue #2058, omp host.ts:56-58). Other runtimes never write it and keep their blocking ask unchanged.
func SetAskHold(dir string, hold time.Duration) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(dir, askHoldFile), []byte(hold.String()), 0o600)
}

// AskHold returns the hold limit recorded with SetAskHold, or (0, false) for runtimes that keep blocking ask.
func AskHold(dir string) (time.Duration, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, askHoldFile)) //nolint:gosec // the bridge's own file
	if err != nil {
		return 0, false
	}

	d, err := time.ParseDuration(strings.TrimSpace(string(raw)))
	if err != nil || d <= 0 {
		return 0, false
	}

	return d, true
}

// AskHoldEnabled reports whether SetAskHold recorded a hold limit in dir.
func AskHoldEnabled(dir string) bool {
	_, ok := AskHold(dir)

	return ok
}

// Detach records that a held ask call ended before an answer arrived (at the hold limit or when the runtime
// canceled the call first), leaving the question open for late delivery in the next prompt (issue #2058).
func Detach(dir string, seq int) error { return Mark(dir, seq, detachedKey, "") }

// Detached reports whether question seq was detached for late delivery.
func Detached(dir string, seq int) bool {
	_, ok := Marked(dir, seq, detachedKey)

	return ok
}

// MarkDelivered records that the late result of detached question seq was sent to the worker, so it is never sent
// twice across polls or daemon restarts (issue #2058).
func MarkDelivered(dir string, seq int) error { return Mark(dir, seq, deliveredKey, "") }

// Delivered reports whether detached question seq already had its late result delivered.
func Delivered(dir string, seq int) bool {
	_, ok := Marked(dir, seq, deliveredKey)

	return ok
}

// WithdrawOpen marks every still-open question in dir as withdrawn, used when a held-ask Dispatch stops, is
// released, or ends before the question is answered (issue #2058).
func WithdrawOpen(dir string) {
	qs, err := Questions(dir)
	if err != nil {
		return
	}

	for _, q := range qs {
		if Withdrawn(dir, q.Seq) || Delivered(dir, q.Seq) {
			continue
		}

		if _, ok, err := Answered(dir, q.Seq); err == nil && ok {
			continue
		}

		if _, refused := Refused(dir, q.Seq); refused {
			continue
		}

		_ = Withdraw(dir, q.Seq)
	}
}
