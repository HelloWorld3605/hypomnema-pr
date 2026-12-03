package githost

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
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
		 "startedAt":"2026-12-03T06:16:03Z","completedAt":"2026-12-03T06:20:00Z",
		 "checkSuite":{"workflowRun":{"event":"push","workflow":{"name":"CI"}}}},
		{"__typename":"CheckRun","name":"Race","status":"COMPLETED","conclusion":"CANCELLED",
		 "startedAt":"2026-12-03T06:16:03Z","completedAt":"2026-12-03T06:18:00Z",
		 "checkSuite":{"workflowRun":{"event":"push","workflow":{"name":"CI"}}}},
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
		Pending: []string{"Docs"}, Failing: []string{"Unit"}, Canceled: []string{"Race"},
		Passed: []string{"migrations-current"},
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

// pages answers each GraphQL request with the next body, and keeps the variables each request sent.
type pages struct {
	bodies []string
	asked  []map[string]any
}

func (p *pages) RoundTrip(r *http.Request) (*http.Response, error) {
	var sent struct {
		Variables map[string]any `json:"variables"`
	}

	_ = json.NewDecoder(r.Body).Decode(&sent)
	p.asked = append(p.asked, sent.Variables)

	body := p.bodies[0]
	p.bodies = p.bodies[1:]

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)),
		Request: r}, nil
}

// Scenario (review round 1 of PR #1783): a commit has more than 100 check suites, and its checks fit one page. The
// read follows the suites' cursor alone and takes the checks once; the workflow run on the second page, still going,
// is pending. A workflow run that failed with no failing check is failing by its workflow's name, and a check whose
// newest run was canceled after a green run is passed.
func TestReadCommitPagesTheSuitesAndJudgesEachRun(t *testing.T) {
	t.Parallel()

	//nolint:misspell // GitHub's value
	first := `{"data":{"repository":{"object":{
		"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false,"endCursor":"c1"},"nodes":[
		{"__typename":"CheckRun","name":"Unit","status":"COMPLETED","conclusion":"SUCCESS",
		 "startedAt":"2026-12-03T06:16:03Z","checkSuite":{"workflowRun":{"event":"push","workflow":{"name":"CI"}}}},
		{"__typename":"CheckRun","name":"Unit","status":"COMPLETED","conclusion":"CANCELLED",
		 "startedAt":"2026-12-03T06:40:00Z","checkSuite":{"workflowRun":{"event":"push","workflow":{"name":"CI"}}}}]}},
		"checkSuites":{"pageInfo":{"hasNextPage":true,"endCursor":"s1"},"nodes":[
		{"status":"COMPLETED","conclusion":"SUCCESS","workflowRun":{"databaseId":1,"url":"u1","workflow":{"name":"CI"}}},
		{"status":"COMPLETED","conclusion":"STARTUP_FAILURE","workflowRun":{"databaseId":2,"url":"u2",
		 "workflow":{"name":"Deploy"}}}]}}}}}`
	second := `{"data":{"repository":{"object":{
		"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}},
		"checkSuites":{"pageInfo":{"hasNextPage":false,"endCursor":"s2"},"nodes":[
		{"status":"IN_PROGRESS","conclusion":null,"workflowRun":{"databaseId":3,"url":"u3","workflow":{"name":"Docs"}}}
		]}}}}}`
	host := &pages{bodies: []string{first, second}}

	got, err := ReadCommit(t.Context(), &http.Client{Transport: host}, Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"},
		"c124f205", "the-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"Docs"}, got.Pending)
	assert.Equal(t, []string{"Deploy"}, got.Failing, "a run that failed to start, with no check")
	assert.Equal(t, []string{"Unit"}, got.Passed, "a canceled rerun does not hide the green run")
	assert.Empty(t, got.Canceled)
	assert.Len(t, got.Runs, 3)

	require.Len(t, host.asked, 2)
	assert.Equal(t, "s1", host.asked[1]["suitesAfter"])
	assert.Nil(t, host.asked[0]["suitesAfter"])
}

// Scenario (review round 2 of PR #1783): the commit a branch is at is GitHub's answer for the branch; an answer
// without a commit is an error.
func TestBranchHead(t *testing.T) {
	t.Parallel()

	repo := Repo{Host: "github.company.example", Path: "team/api"}
	host := &answering{body: `{"name":"main","commit":{"sha":"d7e1c0de5aee11223344"}}`}

	got, err := BranchHead(t.Context(), &http.Client{Transport: host}, repo, "main", "the-token")
	require.NoError(t, err)
	assert.Equal(t, "d7e1c0de5aee11223344", got)
	assert.Equal(t, "https://github.company.example/api/v3/repos/team/api/branches/main", host.asked.URL.String())

	host = &answering{body: `{"name":"main"}`}
	_, err = BranchHead(t.Context(), &http.Client{Transport: host}, repo, "main", "the-token")
	require.Error(t, err)
}
