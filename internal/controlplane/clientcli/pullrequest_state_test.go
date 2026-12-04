package clientcli

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Scenario (issue #1887): once the control plane polls a succeeded Task's pull request, `hypomnema tasks show` and
// `hypomnema tasks list` display its live state (status, checks, review decision), and `--json` includes the full
// pull_request object.
func TestTasksShowAndListDisplayPullRequestState(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)
	ctx := t.Context()

	var run openapi.Run
	w.jsonCmd(t, &run, "", "runs", "create", "--repo", "kl3inIT/demo", "Ship PR badge")

	var tasks openapi.TaskList
	w.jsonCmd(t, &tasks, "", "tasks", "create", run.Id, "--spec", "Add PR state badge")
	taskID := tasks.Data[0].Id

	wk := startWorker(t, w)
	wk.succeed(t, w)

	// Poll the PR with failing checks and changes requested.
	require.NoError(t, w.svc.FollowPullRequests(ctx, func(_ context.Context, f orchestration.FollowedRequest,
	) (githost.Request, githost.RequestState, error) {
		return *f.Hint, githost.RequestState{
			Status:         githost.RequestOpen,
			Checks:         2,
			Failing:        []string{"lint"},
			ReviewDecision: githost.ReviewChangesRequested,
		}, nil
	}, true))

	shownText, err := w.cmd(t, "tasks", "show", taskID)
	require.NoError(t, err)
	assert.Contains(t, shownText,
		"pull request: PR #7 (open, checks failing, changes requested) https://github.com/kl3inIT/demo/pull/7")

	listText, err := w.cmd(t, "tasks", "list")
	require.NoError(t, err)
	assert.Contains(t, listText, "PR #7 (open, checks failing, changes requested)")

	var shown openapi.TaskDetail
	w.jsonCmd(t, &shown, "", "tasks", "show", taskID)
	require.NotNil(t, shown.PullRequest)
	assert.Equal(t, openapi.PullRequestStatusOpen, shown.PullRequest.Status)
	assert.Equal(t, openapi.PullRequestChecksFailing, shown.PullRequest.Checks)
	require.NotNil(t, shown.PullRequest.ReviewDecision)
	assert.Equal(t, openapi.PullRequestReviewDecisionChangesRequested, *shown.PullRequest.ReviewDecision)
	require.NotNil(t, shown.PullRequest.Number)
	assert.Equal(t, 7, *shown.PullRequest.Number)
	assert.NotNil(t, shown.PullRequest.ReadAt)
}
