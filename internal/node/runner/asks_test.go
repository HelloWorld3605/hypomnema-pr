package runner

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The relay of a worker's questions (issue #1553, Q4 and Q5 of the joint design for issues #1546, #1548 and #1553),
// on its bridge directory, with a fake reporter in the daemon's place: the reader of a started worker, without a
// shim, as each new daemon makes one.

// relayRig is a Supervisor and the run directory of dsp_1.
type relayRig struct {
	t   *testing.T
	sup *Supervisor
	dir string
}

func newRelayRig(t *testing.T) *relayRig {
	t.Helper()

	sup := &Supervisor{Home: t.TempDir(), Logger: slog.New(slog.DiscardHandler)}
	dir := sup.dir("dsp_1")
	require.NoError(t, os.MkdirAll(dir, 0o700))

	return &relayRig{t: t, sup: sup, dir: dir}
}

func (g *relayRig) bridge() string { return bridge.Dir(g.dir) }

// reader is the journal reader of a daemon that started (adopted false) or took over (adopted true) the worker.
func (g *relayRig) reader(r daemon.Reporter, adopted bool) *Worker {
	return &Worker{
		id: "dsp_1", dir: g.dir, r: r, logger: g.sup.Logger, adopted: adopted, started: true,
		done: make(chan struct{}),
	}
}

// ask records a question as the worker's ask tool does.
func (g *relayRig) ask(text string) int {
	g.t.Helper()

	seq, err := bridge.Ask(g.bridge(), nodeproto.Ask{Text: text, To: "owner"})
	require.NoError(g.t, err)

	return seq
}

// crashBeforeMark plays a daemon that stopped after it queued the question and before it marked it sent.
func (g *relayRig) crashBeforeMark(seq int) {
	g.t.Helper()

	require.NoError(g.t, os.Remove(filepath.Join(g.bridge(), "asks", strconv.Itoa(seq)+".report")))
}

// Scenario (issue #1553, Q5): the daemon stops between queuing a question and marking it sent, and the next one
// relays it again. Both relays give the report id derived from the bridge question, so the outbox and the control
// plane see one report. When the control plane's answer to it was kept before the restart, the question is marked
// and not sent again.
func TestOneAskRelayedTwiceGivesOneID(t *testing.T) {
	t.Parallel()

	g := newRelayRig(t)
	seq := g.ask("goth or hand-written?")

	first := newReporter()
	g.sup.relay(t.Context(), g.reader(first, false))
	require.Equal(t, []string{daemon.QuestionReportID("dsp_1", seq)}, first.askIDs)

	g.crashBeforeMark(seq)

	second := newReporter()
	g.sup.relay(t.Context(), g.reader(second, true))
	assert.Equal(t, first.askIDs, second.askIDs, "the same report id")

	marked, ok := bridge.Marked(g.bridge(), seq, "report")
	require.True(t, ok)
	assert.Equal(t, first.askIDs[0], marked)

	// Its answer was kept before the next restart, which also came before the mark.
	g.crashBeforeMark(seq)
	g.sup.Asked("dsp_1", first.askIDs[0], "q_1")

	third := newReporter()
	g.sup.relay(t.Context(), g.reader(third, true))
	assert.Zero(t, third.asked(), "not sent again")

	qid, ok := bridge.Marked(g.bridge(), seq, "question")
	require.True(t, ok)
	assert.Equal(t, "q_1", qid)
}

// Scenario (issue #1553, Q4): the worker's ask was withdrawn. Withdrawn before the relay saw it, the question is never
// sent; the report id derived from it is taken out of the outbox, in case a relay stopped before its mark queued it,
// once for each reader. Withdrawn after it was sent, the report it was sent with is taken out if it still waits.
// The daemon's check just before a send finds it either way.
func TestAWithdrawnQuestionIsNeverSent(t *testing.T) {
	t.Parallel()

	g := newRelayRig(t)
	before := g.ask("withdrawn before the relay")
	require.NoError(t, bridge.Withdraw(g.bridge(), before))

	r := newReporter()
	w := g.reader(r, false)
	g.sup.relay(t.Context(), w)
	g.sup.relay(t.Context(), w)

	assert.Zero(t, r.asked(), "never sent")
	assert.Equal(t, []string{daemon.QuestionReportID("dsp_1", before)}, r.withdrawn, "taken out once")
	assert.True(t, g.sup.Withdrawn("dsp_1", daemon.QuestionReportID("dsp_1", before)))

	after := g.ask("withdrawn after it was sent")
	g.sup.relay(t.Context(), w)
	require.Equal(t, 1, r.asked())
	assert.False(t, g.sup.Withdrawn("dsp_1", r.askIDs[0]))

	require.NoError(t, bridge.Withdraw(g.bridge(), after))
	g.sup.relay(t.Context(), w)
	assert.Equal(t, 1, r.asked())
	assert.Equal(t, []string{daemon.QuestionReportID("dsp_1", before), r.askIDs[0]}, r.withdrawn)
	assert.True(t, g.sup.Withdrawn("dsp_1", r.askIDs[0]))
}

// Scenario (issue #1553, the final design review): a node of the earlier release queued a question under a random
// report id and stopped before it marked the bridge question. The new daemon takes that report for the bridge
// question with the same text, oldest first, rather than asking it again under the derived id; a question with no
// such report is asked. The daemon's check just before a send finds a withdrawal of the adopted report too.
func TestAnAskQueuedByAnEarlierReleaseIsAdopted(t *testing.T) {
	t.Parallel()

	g := newRelayRig(t)
	first := g.ask("which?")
	second := g.ask("which?")
	third := g.ask("something else")

	report := func(id string, text string) nodeproto.Report {
		raw, err := json.Marshal(nodeproto.Ask{Text: text, To: "owner"})
		require.NoError(t, err)

		return nodeproto.Report{ReportID: id, Kind: nodeproto.ReportQuestion, DispatchID: "dsp_1", Epoch: 1, Payload: raw}
	}

	r := newReporter()
	r.queued = []nodeproto.Report{
		report("rep_older_a", "which?"), report(daemon.QuestionReportID("dsp_1", 99), "which?"),
		report("rep_older_b", "which?"),
	}
	g.sup.relay(t.Context(), g.reader(r, true))

	marks := func(seq int) string {
		id, _ := bridge.Marked(g.bridge(), seq, "report")

		return id
	}
	assert.Equal(t, "rep_older_a", marks(first), "the oldest queued report of the same text")
	assert.Equal(t, "rep_older_b", marks(second), "the next one, not a derived id of another question")
	assert.Equal(t, []string{daemon.QuestionReportID("dsp_1", third)}, r.askIDs, "only the third is asked")

	require.NoError(t, bridge.Withdraw(g.bridge(), first))
	assert.True(t, g.sup.Withdrawn("dsp_1", "rep_older_a"))

	t.Run("a worker this daemon started adopts nothing", func(t *testing.T) {
		t.Parallel()

		g := newRelayRig(t)
		seq := g.ask("which?")

		r := newReporter()
		r.queued = []nodeproto.Report{report("rep_older_a", "which?")}
		g.sup.relay(t.Context(), g.reader(r, false))
		assert.Equal(t, []string{daemon.QuestionReportID("dsp_1", seq)}, r.askIDs)
	})
}

// Scenario (review round 1 of PR #1722, finding 2): a node of the earlier release queued a question under a random
// report id and stopped before it marked the bridge question; the worker's ask was withdrawn after the upgrade. The
// daemon's check just before a send finds the withdrawal of that report, even before a relay ran; the relay takes
// it out of the outbox and never asks the question. A question of the same text that was not withdrawn keeps its own
// earlier report.
func TestAWithdrawnAskAnEarlierReleaseQueuedIsNotSent(t *testing.T) {
	t.Parallel()

	g := newRelayRig(t)
	withdrawn := g.ask("which?")
	kept := g.ask("which?")
	require.NoError(t, bridge.Withdraw(g.bridge(), withdrawn))

	report := func(id string) nodeproto.Report {
		raw, err := json.Marshal(nodeproto.Ask{Text: "which?", To: "owner"})
		require.NoError(t, err)

		return nodeproto.Report{ReportID: id, Kind: nodeproto.ReportQuestion, DispatchID: "dsp_1", Epoch: 1, Payload: raw}
	}

	r := newReporter()
	r.queued = []nodeproto.Report{report("rep_older_a"), report("rep_older_b")}
	w := g.reader(r, true)
	require.True(t, g.sup.put(w))

	assert.True(t, g.sup.Withdrawn("dsp_1", "rep_older_a"), "found before any relay")
	assert.False(t, g.sup.Withdrawn("dsp_1", "rep_older_b"), "the other question's report")

	g.sup.relay(t.Context(), w)

	assert.Zero(t, r.asked(), "nothing is asked again")
	assert.Contains(t, r.withdrawn, "rep_older_a", "the earlier report is taken out of the outbox")
	assert.NotContains(t, r.withdrawn, "rep_older_b")

	id, _ := bridge.Marked(g.bridge(), kept, "report")
	assert.Equal(t, "rep_older_b", id)
	assert.True(t, g.sup.Withdrawn("dsp_1", "rep_older_a"))
	assert.False(t, g.sup.Withdrawn("dsp_1", "rep_older_b"))
}
