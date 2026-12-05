package e2e

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// refusals is a fakeRunner that also records the questions the control
// plane refused, by report id, with the reason it gave.
type refusals struct {
	*fakeRunner

	mu      sync.Mutex
	refused map[string]string
}

func newRefusals() *refusals {
	return &refusals{fakeRunner: newFakeRunner(), refused: map[string]string{}}
}

func (r *refusals) Refused(_, reportID, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.refused[reportID] = reason
}

func (r *refusals) reason(reportID string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	reason, ok := r.refused[reportID]

	return reason, ok
}

func (r *refusals) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.refused)
}

// vietnamese is n characters of Vietnamese text, more bytes than characters
// in UTF-8, so a limit counted in bytes and one in characters differ.
func vietnamese(n int) string {
	const sentence = "Chạy lại kiểm thử trên máy chủ rồi báo kết quả. "

	s := strings.Repeat(sentence, n/utf8.RuneCountInString(sentence)+1)

	return string([]rune(s)[:n])
}

func (w *world) questions(taskID string) []orchestration.Question {
	w.t.Helper()

	qs, err := w.svc.ListQuestions(w.t.Context(), orchestration.QuestionFilter{TaskID: taskID})
	require.NoError(w.t, err)

	return qs
}

// Scenario: issue #1518. A worker asks a question the control plane refuses
// for good: its text is 4,001 characters of Vietnamese, over the control
// plane's 4,000, counted in characters. The refusal reaches the runner, which
// fails the ask that waits for it, with the control plane's reason, within
// seconds; no question is kept. The worker's shorter retry, exactly 4,000
// characters, is kept once, and its answer reaches the worker.
func TestARefusedQuestionReachesTheAskThatWaitsForIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	r := newRefusals()
	w.startNode(r, w.token)
	task := w.task()

	worker := r.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.eventually(task.ID, orchestration.TaskRunning)

	tooLong, err := worker.Ask(t.Context(), 1, nodeproto.Ask{Text: vietnamese(4001), To: "owner"})
	require.NoError(t, err)

	var reason string

	require.Eventually(t, func() bool {
		reason, _ = r.reason(tooLong)

		return reason != ""
	}, wait, 5*time.Millisecond, "the refusal reaches the ask that waits for it")
	assert.Contains(t, reason, "a question needs a text of at most 4000 characters")
	assert.Empty(t, w.questions(task.ID), "a refused question is not kept")
	assert.NotContains(t, r.snapshot().asked, tooLong)

	retry, err := worker.Ask(t.Context(), 2, nodeproto.Ask{Text: vietnamese(4000), To: "owner"})
	require.NoError(t, err)

	var questionID string

	require.Eventually(t, func() bool {
		questionID = r.snapshot().asked[retry]

		return questionID != ""
	}, wait, 5*time.Millisecond, "the shorter retry is kept")

	qs := w.questions(task.ID)
	require.Len(t, qs, 1, "the question is kept once")
	assert.Equal(t, questionID, qs[0].ID)
	assert.Equal(t, 4000, utf8.RuneCountInString(qs[0].Text))

	_, err = w.svc.AnswerQuestion(t.Context(), questionID, orchestration.AddressOwner,
		orchestration.Answer{Text: "đồng ý"})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		answers := r.snapshot().answers[worker.ID()]

		return len(answers) > 0 && answers[0].ID == questionID
	}, wait, 5*time.Millisecond, "the answer reaches the worker")

	require.NoError(t, worker.AnswerReceived(t.Context(), questionID))
	require.NoError(t, worker.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)
	assert.Equal(t, 1, r.count(), "only the long question was refused")
}

// Scenario: issue #1518, across a restart. The worker asks while no daemon
// runs, so its question waits in the outbox; the new daemon sends it after
// it reconnects, the control plane refuses it, and the refusal reaches the
// new daemon's runner.
func TestAQuestionRefusedAfterARestartReachesTheAsk(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()

	worker := first.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.eventually(task.ID, orchestration.TaskRunning)
	require.NoError(t, stop())

	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)

	h, err := db.Get(t.Context(), worker.ID())
	require.NoError(t, err)

	payload, err := json.Marshal(nodeproto.Ask{Text: vietnamese(4001), To: "owner"})
	require.NoError(t, err)
	require.NoError(t, db.Enqueue(t.Context(), nodeproto.Report{
		ReportID: "rep_asked_while_away", Kind: nodeproto.ReportQuestion, DispatchID: h.ID, Epoch: h.Epoch,
		Payload: payload,
	}))
	require.NoError(t, db.Close())

	second := newRefusals()
	w.startNode(second, w.token)

	var reason string

	require.Eventually(t, func() bool {
		reason, _ = second.reason("rep_asked_while_away")

		return reason != ""
	}, wait, 5*time.Millisecond, "the refusal after the reconnect reaches the ask")
	assert.Contains(t, reason, "at most 4000 characters")
	assert.Empty(t, w.questions(task.ID))
}

// Refused is the daemon's word that a question was refused for good, which the
// tests of other scenarios do not follow.
func (r *fakeRunner) Refused(string, string, string) {}
