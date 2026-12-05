package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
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

	return writeAtomic(filepath.Join(dir, askHoldFile), []byte(hold.String()))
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

// Delivery is the session/prompt request that carries a detached question's late result to the worker (issue
// #2096): the turn that sent it, the session it was sent on and its JSON-RPC request id. The turn tells this turn's
// markers from those an earlier turn left in a reused bridge directory, whose session and request ids may be the
// same.
type Delivery struct {
	Turn    string `json:"turn"`
	Session string `json:"session"`
	Prompt  int    `json:"prompt"`
}

// MarkDelivered records, before the late result of detached question seq is sent, the request that carries it, so
// it is never sent twice across polls or daemon restarts (issues #2058, #2096), and a restarted daemon knows which
// prompt's answer to wait for.
func MarkDelivered(dir string, seq int, d Delivery) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}

	return Mark(dir, seq, deliveredKey, string(raw))
}

// Undeliver takes back MarkDelivered for a late result whose send failed, so it is sent again.
func Undeliver(dir string, seq int) error {
	err := os.Remove(filepath.Join(asks(dir), fmt.Sprintf("%d.%s", seq, deliveredKey)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	return err
}

// Delivered reports whether detached question seq already had its late result delivered.
func Delivered(dir string, seq int) bool {
	_, ok := Marked(dir, seq, deliveredKey)

	return ok
}

// DeliveredIn returns the request MarkDelivered recorded for question seq; false when there is none, or when the
// marker names none (one an earlier release wrote, which Delivered still counts).
func DeliveredIn(dir string, seq int) (Delivery, bool) {
	raw, ok := Marked(dir, seq, deliveredKey)
	if !ok {
		return Delivery{}, false
	}

	var d Delivery
	if json.Unmarshal([]byte(raw), &d) != nil || d.Session == "" || d.Prompt == 0 {
		return Delivery{}, false
	}

	return d, true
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
