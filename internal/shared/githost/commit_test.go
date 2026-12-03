package githost

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1780): the CI of a commit of main is read as a pull request's head is, without isRequired: every
// check is judged. A workflow run still going is pending; a check suite of an App with no run of its own, QUEUED for
// ever, is not; a canceled check is told apart from a failed one; each workflow run comes with its id and page.
func TestReadCommit(t *testing.T) {
	t.Parallel()

	//nolint:misspell // GitHub's value
	host := &answering{body: `{"data":{"repository":{"object":{
		"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[
		{"__typename":"CheckRun","name":"Unit","status":"COMPLETED","conclusion":"FAILURE",
		 "startedAt":"2026-12-03T06:16:03Z","completedAt":"2026-12-03T06:20:00Z"},
		{"__typename":"CheckRun","name":"Race","status":"COMPLETED","conclusion":"CANCELLED",
		 "startedAt":"2026-12-03T06:16:03Z","completedAt":"2026-12-03T06:18:00Z"},
		{"__typename":"StatusContext","context":"migrations-current","state":"SUCCESS",
		 "createdAt":"2026-12-03T06:16:00Z"}]}},
		"checkSuites":{"nodes":[
		{"status":"QUEUED","conclusion":null,"workflowRun":null},
		{"status":"COMPLETED","conclusion":"FAILURE","workflowRun":{"databaseId":47048733681,
		 "url":"https://github.com/kl3inIT/hypomnema/actions/runs/47048733681","workflow":{"name":"CI"}}},
		{"status":"IN_PROGRESS","conclusion":null,"workflowRun":{"databaseId":47048733690,
		 "url":"https://github.com/kl3inIT/hypomnema/actions/runs/47048733690","workflow":{"name":"Docs"}}}]}}}}}`}
	repo := Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}

	got, err := ReadCommit(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "the-token")
	require.NoError(t, err)
	assert.Equal(t, CommitCI{
		Checks: 3, Pending: []string{"Docs"}, Failing: []string{"Unit"}, Canceled: []string{"Race"},
		Runs: []WorkflowRun{
			{Name: "CI", ID: 47048733681, URL: "https://github.com/kl3inIT/hypomnema/actions/runs/47048733681",
				Conclusion: "FAILURE"},
			{Name: "Docs", ID: 47048733690, URL: "https://github.com/kl3inIT/hypomnema/actions/runs/47048733690"},
		},
	}, got)
	assert.Equal(t, "https://api.github.com/graphql", host.asked.URL.String())

	host = &answering{body: `{"data":{"repository":{"object":null}},"errors":[{"message":"not found"}]}`}
	_, err = ReadCommit(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "the-token")
	require.ErrorContains(t, err, "no commit")
}

// Scenario (issue #1780): whether a later commit of main contains a merge commit is GitHub's comparison of the two:
// ahead or identical contains it, behind or diverged does not; a commit is not compared with itself.
func TestCommitContains(t *testing.T) {
	t.Parallel()

	repo := Repo{Host: "github.company.example", Path: "team/api"}

	for status, want := range map[string]bool{"ahead": true, "identical": true, "behind": false, "diverged": false} {
		host := &answering{body: `{"status":"` + status + `","ahead_by":1}`}

		got, err := CommitContains(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "d7e1c0de", "the-token")
		require.NoError(t, err)
		assert.Equal(t, want, got, status)
		assert.Equal(t, "https://github.company.example/api/v3/repos/team/api/compare/c124f205...d7e1c0de?per_page=1",
			host.asked.URL.String())
	}

	host := &answering{status: http.StatusInternalServerError}
	got, err := CommitContains(t.Context(), &http.Client{Transport: host}, repo, "C124F205", "c124f205", "the-token")
	require.NoError(t, err)
	assert.True(t, got)
	assert.Nil(t, host.asked, "the same commit is not asked")

	_, err = CommitContains(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "../../x", "the-token")
	require.Error(t, err)
}

// Scenario (review round 1 of PR #1783): the push's run of the check Required failed, and a later run of a check of the
// same name, from workflow_dispatch, was canceled. The cancel does not hide the failure.
func TestReviewCanceledCheckDoesNotMaskFailureWithSameName(t *testing.T) {
	t.Parallel()

	//nolint:misspell // GitHub's value
	host := &answering{body: `{"data":{"repository":{"object":{
		"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[
		{"__typename":"CheckRun","name":"Required","status":"COMPLETED","conclusion":"FAILURE",
		 "startedAt":"2026-12-03T06:16:03Z","completedAt":"2026-12-03T06:20:00Z",
		 "checkSuite":{"workflowRun":{"event":"push","workflow":{"name":"CI"}}}},
		{"__typename":"CheckRun","name":"Required","status":"COMPLETED","conclusion":"CANCELLED",
		 "startedAt":"2026-12-03T06:30:00Z","completedAt":"2026-12-03T06:31:00Z",
		 "checkSuite":{"workflowRun":{"event":"workflow_dispatch","workflow":{"name":"CI"}}}}]}},
		"checkSuites":{"nodes":[]}}}}}`}

	got, err := ReadCommit(t.Context(), &http.Client{Transport: host}, Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"},
		"c124f205", "the-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"Required"}, got.Failing)
}
