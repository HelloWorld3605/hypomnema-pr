package listening_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
)

// Issue #1351 (final review of PR #1325, P2): an ordinary error notice that merely mentions "out of quota", given as
// the question meets the search's deadline, is no quota: the pool did not confirm one, so the search's time ran out,
// a timeout, and the backend does not rest until 00:00 UTC.
func TestReviewAnErrorNoticeMerelyMentioningQuotaDoesNotProveQuota(t *testing.T) {
	t.Parallel()

	c := newClock()
	m := &fakeMuse{answer: func(int, muse.Question) (muse.Result, error) {
		c.Advance(6*time.Minute - 25*time.Second)

		return muse.Result{Outcome: muse.OutcomeError, Thread: museThread,
			Note: "Muse answered with an error: Could not check whether your account is out of quota"}, nil
	}}

	got, err := museService(c, m, newPages(t)).Search(t.Context(), plan([]string{listening.SourceThreads}, "VETC"),
		listening.Caller{})
	require.NoError(t, err)

	assert.Equal(t, listening.CodeTimeout, coverageOf(t, got, listening.SourceThreads).Code)
}
