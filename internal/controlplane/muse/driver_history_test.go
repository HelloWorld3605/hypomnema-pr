package muse

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #1351 (CodeRabbit on PR #1325, driver.go:710): a continued thread whose earlier messages render after the
// page reads ready. The page is ready at once, but the thread's history, its last prompt with it, shows only a few
// reads later; the baseline waits for it, so the answer is the new one alone (www's _live_continuation).
func TestAThreadsHistoryThatLoadsLateIsNotTheNewAnswer(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := site()
		m.path = "/thread/" + aThread
		// Before the history renders the thread shows no message.
		m.before = chat{}
		m.historyAfter = 3
		m.history = &chat{Count: 2, Last: "the old answer"}
		// After the send the earlier answer stays at rest past stable before the new one begins.
		m.after = slices.Repeat([]chat{{Count: 2, Last: "the old answer"}}, 10)
		m.after = append(m.after, chat{Count: 2, Last: "the old answer", Busy: true},
			chat{Count: 3, Last: "The new", Busy: true}, chat{Count: 3, Last: "The new answer"})
		m.messages = []answerMessage{{text: "the first answer"}, {text: "the old answer"}, {text: "The new answer"}}

		page := &navigating{fakePage: &fakePage{answer: m.eval}, site: m}

		a, _, err := newDriver(page).ask(t.Context(), "and then?", aThread, "what came before?", deadline())
		require.NoError(t, err)
		assert.Equal(t, "The new answer", a.Text)
		assert.Greater(t, m.historyReads, m.historyAfter, "the baseline waited for the history")
	})
}

// A continued thread whose history never shows is not ready, and nothing is sent (www's _open_saved).
func TestAThreadsHistoryThatNeverLoadsSendsNothing(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := site()
		m.path = "/thread/" + aThread
		m.historyAfter = 1 << 30

		page := &navigating{fakePage: &fakePage{answer: m.eval}, site: m}

		_, sent, err := newDriver(page).ask(t.Context(), "and then?", aThread, "what came before?", deadline())
		require.ErrorIs(t, err, ErrPageNotReady)
		assert.False(t, sent)
		assert.NotContains(t, page.took(), "click", "nothing was sent")
	})
}

// Issue #1542 (review of PR #1531): opening a continued thread and waiting for its history share one window of
// ready, as www's _open_saved has one page_ready_timeout for the whole reopen. A page that reads ready late in it
// leaves the history only the rest; the wait does not start a second window of its own, which let a question spend
// twice ready before its send.
func TestAThreadsHistoryIsWaitedForWithinTheOpeningsWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := site()
		m.path = "/thread/" + aThread
		// The page reads ready about two thirds into ready (a read a poll), and its history never shows.
		m.readyAfter = int(2 * fastTimings.ready / fastTimings.poll / 3)
		m.historyAfter = 1 << 30

		page := &navigating{fakePage: &fakePage{answer: m.eval}, site: m}
		start := time.Now()

		_, sent, err := newDriver(page).ask(t.Context(), "and then?", aThread, "what came before?", deadline())
		require.ErrorIs(t, err, ErrPageNotReady)
		assert.False(t, sent)
		assert.Positive(t, m.historyReads, "the history was waited for")
		assert.LessOrEqual(t, time.Since(start), fastTimings.ready+2*fastTimings.poll,
			"the opening and the history's wait took one window of ready, not two")
	})
}
