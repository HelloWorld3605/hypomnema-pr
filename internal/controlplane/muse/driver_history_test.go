package muse

import (
	"slices"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #1351 (CodeRabbit on PR #1325, driver.go:710): a continued thread whose earlier messages render after the
// page reads ready. The page is ready at once, but the thread's history shows only later: the baseline read sees no
// message, the history comes in after the send, then the new answer. The answer must be the new one alone.
func TestAThreadsHistoryThatLoadsLateIsNotTheNewAnswer(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := site()
		m.path = "/thread/" + aThread
		// Before the send the history has not rendered yet.
		m.before = chat{}
		// After it, the earlier answer renders and rests past stable before the new one begins.
		m.after = slices.Repeat([]chat{{Count: 2, Last: "the old answer"}}, 10)
		m.after = append(m.after, chat{Count: 2, Last: "the old answer", Busy: true},
			chat{Count: 3, Last: "The new", Busy: true}, chat{Count: 3, Last: "The new answer"})
		m.messages = []answerMessage{{text: "the first answer"}, {text: "the old answer"}, {text: "The new answer"}}

		page := &navigating{fakePage: &fakePage{answer: m.eval}, site: m}

		a, _, err := newDriver(page).ask(t.Context(), "and then?", aThread, deadline())
		require.NoError(t, err)
		assert.Equal(t, "The new answer", a.Text)
	})
}
