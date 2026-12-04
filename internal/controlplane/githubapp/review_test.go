package githubapp_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
)

// Scenario (issue #1801): a broad Task's pull request is followed, a review comes before its merge. GitHub tells the
// App that a workflow run on it completed while its required check still runs: no reviewer Task. Once the check
// passed, the next delivery reads it green and the control plane creates the reviewer Task of that head itself,
// without the coordinator; the same news sent again creates no second one.
func TestAWorkflowRunThatEndsGreenStartsTheReviewOnce(t *testing.T) {
	t.Parallel()

	const head = "bb0eaebac2b5be9cd87746dc05be515f99e96335"

	w := newMainApp(t)
	_, run, author := w.succeededTask(1801)
	w.gh.Push(head)

	reviews := func() []string {
		tasks, err := w.svc.ListTasks(t.Context(), run)
		require.NoError(t, err)

		var specs []string

		for _, task := range tasks {
			if task.Profile == "reviewer" {
				specs = append(specs, task.Spec)
			}
		}

		return specs
	}

	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "run-1",
		githubapptest.WorkflowRunCompleted(1801, "success")))
	assert.Empty(t, reviews(), "its required check still runs")

	w.gh.Conclude("SUCCESS")

	for i := range 2 {
		require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", fmt.Sprintf("run-%d", i+2),
			githubapptest.WorkflowRunCompleted(1801, "success")))
	}

	specs := reviews()
	require.Len(t, specs, 1, "one reviewer Task for the head")
	assert.True(t, strings.HasPrefix(specs[0],
		"Review pull request: https://github.com/kl3inIT/hypomnema/pull/1801\nHead: "+head+"\n"), specs[0])
	assert.Contains(t, specs[0], "## The spec the change was made from (Task "+author+")\n\nfix the bug")
}
