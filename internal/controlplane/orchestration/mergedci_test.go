package orchestration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Scenario (issue #1780): a Task's pull request merged into main, read by the minute's pass. Its Run waits for the
// CI on main at the merge commit: it is told once, and two calls for the same merge commit, as two deliveries that
// arrive together, write one wake-up. Once the Run is no longer open it waits for nothing and is told nothing.
func TestTheCIAfterAMergeIsToldOnceWhileTheRunIsOpen(t *testing.T) {
	t.Parallel()

	const pr = "https://github.com/kl3inIT/hypomnema/pull/1777"

	w := newWorld(t)
	ctx := t.Context()
	chat, err := w.s.CreateChat(ctx, "", "Ship")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Ship", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Spec: "fix the bug"})[0]
	_, c := w.start(task.ID)
	require.NoError(t, w.finish(c, withPR(success("Merged."), pr)))

	repo := githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}
	merged := func(context.Context, FollowedRequest) (githost.Request, githost.RequestState, error) {
		return githost.Request{Repo: repo, Number: 1777}, githost.RequestState{
			Status: githost.RequestMerged, Head: "abc1234", Base: "main", MergeCommit: "C124F20541CDA620",
		}, nil
	}
	require.NoError(t, w.s.FollowPullRequests(ctx, merged, true))

	waits, err := w.s.MergedCIWaits(ctx, githost.Repo{Host: "github.com", Path: "kl3init/hypomnema"})
	require.NoError(t, err)
	require.Len(t, waits, 1)
	assert.Equal(t, MergedCIWait{
		Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, RunID: w.run.ID, TaskID: task.ID,
		DispatchID: waits[0].DispatchID, PullRequest: pr, Base: "main",
		MergeCommit: "c124f20541cda620",
	}, waits[0])

	all, err := w.s.OpenMergedCIWaits(ctx)
	require.NoError(t, err)
	assert.Equal(t, waits, all, "the waits of every repository")

	ci := MergedCI{Commit: "c124f20541cda620", Conclusion: MergedCIPassed, Runs: []githost.WorkflowRun{
		{Name: "CI", ID: 7, URL: "https://github.com/kl3inIT/hypomnema/actions/runs/7", Conclusion: "SUCCESS"},
	}}

	woken, err := w.s.WakeMergedCI(ctx, waits[0], ci)
	require.NoError(t, err)
	assert.True(t, woken)

	woken, err = w.s.WakeMergedCI(ctx, waits[0], ci)
	require.NoError(t, err)
	assert.False(t, woken, "told once for the merge commit")

	wakes := undeliveredWakes(t, w, chat.ID)
	require.NotEmpty(t, wakes)
	assert.Contains(t, wakes[len(wakes)-1], "CI on main passed at c124f20541cd, the merge of pull request "+pr)
	assert.Contains(t, wakes[len(wakes)-1], "CI success (run 7, https://github.com/kl3inIT/hypomnema/actions/runs/7)")

	waits2, err := w.s.MergedCIWaits(ctx, repo)
	require.NoError(t, err)
	assert.Empty(t, waits2, "the wait ended with its wake-up")

	all, err = w.s.OpenMergedCIWaits(ctx)
	require.NoError(t, err)
	assert.Empty(t, all)

	require.NoError(t, w.s.FinishRun(ctx, w.run.ID))

	woken, err = w.s.WakeMergedCI(ctx, MergedCIWait{
		RunID: w.run.ID, TaskID: task.ID, PullRequest: pr, Base: "main", MergeCommit: "0123456789abcdef",
	}, ci)
	require.NoError(t, err)
	assert.False(t, woken, "a finished Run is told nothing")
}
