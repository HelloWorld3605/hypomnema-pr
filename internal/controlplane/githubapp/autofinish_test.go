package githubapp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Review round 2 of PR #1810: the App lower-cases a repository's name while the report's evidence keeps the owner's
// capitals, so a delivery must find the pull request the lookup kept. A reopened pull request is followed again
// (issue #1802).

func TestAReopenedDeliveryFindsThePullRequestOfAMixedCaseRepository(t *testing.T) {
	t.Parallel()

	w := newMainApp(t)
	_, run, _ := w.succeededTask(1802)

	require.Equal(t, http.StatusAccepted, w.deliver("pull_request", "closed-1802", pullRequestBody("closed", false)))
	require.Equal(t, http.StatusAccepted, w.deliver("pull_request", "reopened-1802", pullRequestBody("reopened", false)))

	assert.Equal(t, []string{"closed", "reopened"}, pullRequestStates(t, w.svc, run),
		"the reopened delivery finds the pull request whose report has the owner's capitals")
}

// Review round 2 of PR #1810: a pull request found for a Dispatch is still settled by the App's delivery after its
// Task ended other than succeeded.

func TestAClosedDeliverySettlesATrackedPullRequestAfterItsTaskIsCanceled(t *testing.T) {
	t.Parallel()

	w := newMainApp(t)
	_, run, task := w.succeededTask(1802)

	// A failed required check sends the author a follow-up on the same Task; the owner then cancels it.
	failing := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
		return *f.Hint, githost.RequestState{
			Status: githost.RequestOpen, Head: githubapptest.Head, AutoMerge: true, Failed: []string{"Required"},
		}, nil
	}
	require.NoError(t, w.svc.FollowPullRequests(t.Context(), failing, true))
	require.NoError(t, w.svc.CancelTask(t.Context(), task))

	require.Equal(t, http.StatusAccepted, w.deliver("pull_request", "closed-1802", pullRequestBody("closed", false)))

	assert.Equal(t, []string{"failed", "closed"}, pullRequestStates(t, w.svc, run),
		"the close of a pull request found before the cancel still reaches its Dispatch")
}

// pullRequestBody is a pull_request delivery of kl3inIT/hypomnema's number 1802, with the owner's capitals, as
// GitHub sends it.
func pullRequestBody(action string, merged bool) []byte {
	return []byte(fmt.Sprintf(`{"action":%q,"installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},`+
		`"pull_request":{"number":1802,"state":%q,"merged":%t,"head":{"sha":"0c0ffee1","ref":"hyp/fix"},`+
		`"base":{"ref":"main"}}}`, action, action, merged))
}

// pullRequestStates is what the Run's pull_request escalations said, oldest first.
func pullRequestStates(t *testing.T, svc *orchestration.Service, run string) []string {
	t.Helper()

	page, err := svc.ListEvents(t.Context(), 0, orchestration.EventFilter{RunID: run}, 0)
	require.NoError(t, err)

	var out []string

	for _, e := range page.Events {
		if e.Kind != orchestration.EventEscalation {
			continue
		}

		var payload struct {
			Kind  string `json:"kind"`
			State string `json:"state"`
		}

		require.NoError(t, json.Unmarshal(e.Payload, &payload))

		if payload.Kind == string(orchestration.EscalationPullRequest) {
			out = append(out, payload.State)
		}
	}

	return out
}
