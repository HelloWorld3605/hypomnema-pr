package githost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1053): the control plane reads a pull request it follows. On GitHub one GraphQL query gives
// its state, head, conflict and the required checks of its head: a required check that failed is named, by its
// newest run, so one rerun green after a failure is not; a check that is not required, or a pending one, is not.
// GitLab's merge request gives its state, conflict and its head pipeline. The token goes as a bearer to the host's
// API alone, and an answer that is not 200 names only its status.
func TestReadRequest(t *testing.T) {
	t.Parallel()

	rollup := `{"data":{"repository":{"pullRequest":{"state":"OPEN","mergeable":"CONFLICTING",
		"headRefOid":"abc1234def","commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[
		{"__typename":"CheckRun","name":"Required","status":"COMPLETED","conclusion":"FAILURE",
		 "startedAt":"2026-11-22T10:00:00Z","isRequired":true},
		{"__typename":"CheckRun","name":"Race","status":"COMPLETED","conclusion":"FAILURE",
		 "startedAt":"2026-11-22T10:00:00Z","isRequired":true},
		{"__typename":"CheckRun","name":"Race","status":"COMPLETED","conclusion":"SUCCESS",
		 "startedAt":"2026-11-22T10:20:00Z","isRequired":true},
		{"__typename":"CheckRun","name":"Web","status":"IN_PROGRESS","conclusion":null,
		 "startedAt":"2026-11-22T10:00:00Z","isRequired":true},
		{"__typename":"StatusContext","context":"CodeRabbit","state":"FAILURE",
		 "createdAt":"2026-11-22T10:00:00Z","isRequired":false}
		]}}}}]}}}}}`

	host := &answering{body: rollup}
	r := Request{Repo: Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, Number: 1054}

	got, err := ReadRequest(t.Context(), &http.Client{Transport: host}, GitHub, r, "the-token")
	require.NoError(t, err)
	assert.Equal(t, RequestState{
		Status: RequestOpen, Head: "abc1234def", Conflict: true, Failed: []string{"Required"},
		Checks: 3, Pending: []string{"Web"}, Failing: []string{"Required"},
	}, got, "Race passed on its rerun; Web is pending; CodeRabbit is not required")

	assert.Equal(t, "https://api.github.com/graphql", host.asked.URL.String())
	assert.Equal(t, http.MethodPost, host.asked.Method)
	assert.Equal(t, "Bearer the-token", host.asked.Header.Get("Authorization"))

	body, err := io.ReadAll(host.asked.Body)
	require.NoError(t, err)

	var sent struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	require.NoError(t, json.Unmarshal(body, &sent))
	assert.Contains(t, sent.Query, "isRequired(pullRequestNumber: $number)")
	assert.Equal(t, map[string]any{"owner": "kl3inIT", "name": "hypomnema", "number": float64(1054)}, sent.Variables)

	host = &answering{body: `{"data":{"repository":{"pullRequest":{"state":"MERGED","mergeable":"UNKNOWN",
		"headRefOid":"abc1234def","baseRefName":"main","mergeCommit":{"oid":"c124f205"},"commits":{"nodes":[]}}}}}`}
	r.Repo.Host = "github.company.example"
	got, err = ReadRequest(t.Context(), &http.Client{Transport: host}, GitHub, r, "the-token")
	require.NoError(t, err)
	assert.Equal(t, RequestState{Status: RequestMerged, Head: "abc1234def", Base: "main", MergeCommit: "c124f205"}, got,
		"a merged pull request says the branch it merged into and its merge commit (issue #1780)")
	assert.Equal(t, "https://github.company.example/api/graphql", host.asked.URL.String())

	host = &answering{body: `{"state":"opened","has_conflicts":false,"sha":"0123abcd",
		"head_pipeline":{"status":"failed"}}`}
	gl := Request{Repo: Repo{Host: "gitlab.company.example", Path: "team/platform/api"}, Number: 7}
	got, err = ReadRequest(t.Context(), &http.Client{Transport: host}, GitLab, gl, "the-token")
	require.NoError(t, err)
	assert.Equal(t, RequestState{
		Status: RequestOpen, Head: "0123abcd", Failed: []string{"pipeline"}, Checks: 1, Failing: []string{"pipeline"},
	}, got)
	assert.Equal(t, "https://gitlab.company.example/api/v4/projects/team%2Fplatform%2Fapi/merge_requests/7",
		host.asked.URL.String())

	host = &answering{body: `{"state":"merged","has_conflicts":false,"sha":"0123abcd","head_pipeline":null}`}
	got, err = ReadRequest(t.Context(), &http.Client{Transport: host}, GitLab, gl, "the-token")
	require.NoError(t, err)
	assert.Equal(t, RequestMerged, got.Status)

	host = &answering{status: http.StatusUnauthorized, body: "bad credentials: the-token"}
	_, err = ReadRequest(t.Context(), &http.Client{Transport: host}, GitLab, gl, "the-token")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "the-token")
	assert.Contains(t, err.Error(), "HTTP 401")
}

// Scenario (issue #1456): a pull request's CI is pending while any check of its head runs, required or not, and while
// a workflow run of its head has not completed, before its first check run exists too; the required status of a
// quick side workflow, green, does not make it passed. A check suite with no workflow run, which an installed App
// without a run of its own leaves QUEUED for ever, is not waited for. Failures are still the required checks'.
func TestReadRequestPendsOnEveryRunningCheckAndWorkflowRun(t *testing.T) {
	t.Parallel()

	rollup := func(contexts, suites string) string {
		return `{"data":{"repository":{"pullRequest":{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"abc1234",
			"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[` + contexts + `]}},
			"checkSuites":{"nodes":[` + suites + `]}}}]}}}}}`
	}

	const (
		side = `{"__typename":"StatusContext","context":"migrations-current","state":"SUCCESS",
			"createdAt":"2026-11-29T19:32:48Z","isRequired":true}`
		sideSuite = `{"status":"COMPLETED","workflowRun":{"workflow":{"name":"Migration numbers on main"}}}`
		otherApp  = `{"status":"QUEUED","workflowRun":null}`
	)

	r := Request{Repo: Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, Number: 1454}
	read := func(body string) RequestState {
		t.Helper()

		got, err := ReadRequest(t.Context(), &http.Client{Transport: &answering{body: body}}, GitHub, r, "the-token")
		require.NoError(t, err)

		return got
	}

	// The CI workflow's run is queued: none of its check runs exists yet.
	got := read(rollup(side, sideSuite+`,{"status":"QUEUED","workflowRun":{"workflow":{"name":"CI"}}},`+otherApp))
	assert.Equal(t, []string{"CI"}, got.Pending, "the CI workflow's run has not completed")

	// Its jobs run; Required waits for them, so its check run does not exist yet.
	got = read(rollup(side+`,{"__typename":"CheckRun","name":"Static","status":"IN_PROGRESS",
		"startedAt":"2026-11-29T19:34:17Z","isRequired":false},{"__typename":"CheckRun","name":"Race (clients)",
		"status":"QUEUED","isRequired":false}`,
		sideSuite+`,{"status":"IN_PROGRESS","workflowRun":{"workflow":{"name":"CI"}}},`+otherApp))
	assert.Equal(t, []string{"CI", "Race (clients)", "Static"}, got.Pending)

	// Every check and workflow run ended; a check that is not required failed, the required ones passed.
	got = read(rollup(side+`,{"__typename":"CheckRun","name":"Static","status":"COMPLETED","conclusion":"FAILURE",
		"startedAt":"2026-11-29T19:34:17Z","isRequired":false},{"__typename":"CheckRun","name":"Required",
		"status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-11-29T19:40:00Z",
		"completedAt":"2026-11-29T19:40:09Z","isRequired":true}`,
		sideSuite+`,{"status":"COMPLETED","workflowRun":{"workflow":{"name":"CI"}}},`+otherApp))
	assert.Empty(t, got.Pending, "another App's queued suite is not waited for")
	assert.Empty(t, got.Failing, "only the required checks fail the wait")
	assert.Equal(t, 2, got.Checks)
	assert.Equal(t, "2026-11-29T19:40:09Z", got.Completed)
}

// paging answers GitHub's GraphQL by the cursor asked for: the first page without one, the next with it.
type paging struct {
	pages  map[string]string
	afters []string
}

func (p *paging) RoundTrip(r *http.Request) (*http.Response, error) {
	var sent struct {
		Variables map[string]any `json:"variables"`
	}

	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &sent)

	after, _ := sent.Variables["after"].(string)
	p.afters = append(p.afters, after)

	return (&answering{body: p.pages[after]}).RoundTrip(r)
}

// Scenario (issue #1053, review round 2): a pull request with more than 100 checks has them on several pages. The
// read follows the end cursor until there is no next page, as gh does, so a required check that failed on the
// second page is named.
func TestReadRequestReadsEveryPageOfChecks(t *testing.T) {
	t.Parallel()

	page := func(check, next string) string {
		info := `{"hasNextPage":false,"endCursor":null}`
		if next != "" {
			info = `{"hasNextPage":true,"endCursor":"` + next + `"}`
		}

		return `{"data":{"repository":{"pullRequest":{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"abc1234",
			"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"pageInfo":` + info + `,"nodes":[` +
			check + `]}}}}]}}}}}`
	}

	host := &paging{pages: map[string]string{
		"": page(`{"__typename":"CheckRun","name":"Lint","status":"COMPLETED","conclusion":"SUCCESS",
			"startedAt":"2026-11-22T10:00:00Z","isRequired":true}`, "Y3Vyc29yOjEwMA=="),
		"Y3Vyc29yOjEwMA==": page(`{"__typename":"CheckRun","name":"Required","status":"COMPLETED",
			"conclusion":"FAILURE","startedAt":"2026-11-22T10:00:00Z","isRequired":true}`, ""),
	}}
	r := Request{Repo: Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, Number: 1054}

	got, err := ReadRequest(t.Context(), &http.Client{Transport: host}, GitHub, r, "the-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"Required"}, got.Failed)
	assert.Equal(t, []string{"", "Y3Vyc29yOjEwMA=="}, host.afters, "two pages, the second by the first's cursor")
}

// hosting answers GitHub's REST list of a branch's pull requests and its GraphQL read of one, by number.
type hosting struct {
	open  map[string]int // head "owner:branch" → its open pull request
	pulls map[int]string // number → its head branch
	asked []string       // what was asked, in order
	state map[int]string // number → its state, OPEN when not set
	armed map[int]bool   // number → auto-merge armed
}

func (h *hosting) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet {
		head := r.URL.Query().Get("head")
		h.asked = append(h.asked, r.URL.Host+r.URL.Path+"?head="+head+"&state="+r.URL.Query().Get("state"))

		if n, ok := h.open[head]; ok {
			return (&answering{body: `[{"number":` + strconv.Itoa(n) + `,"html_url":"x"}]`}).RoundTrip(r)
		}

		return (&answering{body: `[]`}).RoundTrip(r)
	}

	var sent struct {
		Variables struct {
			Number int `json:"number"`
		} `json:"variables"`
	}

	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &sent)
	n := sent.Variables.Number
	h.asked = append(h.asked, "graphql #"+strconv.Itoa(n))

	state, armed := cmp.Or(h.state[n], "OPEN"), "null"
	if h.armed[n] {
		armed = `{"enabledAt":"2026-11-25T10:00:00Z"}`
	}

	return (&answering{body: `{"data":{"repository":{"pullRequest":{"state":"` + state + `","mergeable":"MERGEABLE",
		"headRefOid":"abc1234","headRefName":"` + h.pulls[n] + `","autoMergeRequest":` + armed + `,
		"commits":{"nodes":[]}}}}}`}).RoundTrip(r)
}

// Scenario (issue #1168): the control plane finds a Task's pull request by its branch, as Coder's gitsync does. A
// hint whose head is the Task's branch is read alone, even once it merged and left the branch's open list; a hint
// naming a pull request of another branch is dropped for the branch's own, looked up with head=owner:branch; a
// branch with no open pull request is ErrNoRequest. Whether auto-merge is armed is read from the host.
func TestFindRequestFindsTheBranchsPullRequest(t *testing.T) {
	t.Parallel()

	repo := Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}
	host := &hosting{
		open:  map[string]int{"kl3inIT:hyp/tsk_a": 1160},
		pulls: map[int]string{1160: "hyp/tsk_a", 1156: "hyp/tsk_b", 1150: "hyp/tsk_a"},
		state: map[int]string{1150: "MERGED"},
		armed: map[int]bool{1160: true},
	}
	client := &http.Client{Transport: host}

	r, st, err := FindRequest(t.Context(), client, GitHub, repo, "hyp/tsk_a", nil, "the-token")
	require.NoError(t, err)
	assert.Equal(t, Request{Repo: repo, Number: 1160}, r)
	assert.Equal(t, RequestState{Status: RequestOpen, Head: "abc1234", Branch: "hyp/tsk_a", AutoMerge: true}, st)
	assert.Equal(t, []string{
		"api.github.com/repos/kl3inIT/hypomnema/pulls?head=kl3inIT:hyp/tsk_a&state=open", "graphql #1160",
	}, host.asked)

	host.asked = nil
	other := Request{Repo: repo, Number: 1156}
	r, _, err = FindRequest(t.Context(), client, GitHub, repo, "hyp/tsk_a", &other, "the-token")
	require.NoError(t, err)
	assert.Equal(t, 1160, r.Number, "the hint's head is another branch: the branch's own pull request wins")
	assert.Equal(t, []string{
		"graphql #1156", "api.github.com/repos/kl3inIT/hypomnema/pulls?head=kl3inIT:hyp/tsk_a&state=open",
		"graphql #1160",
	}, host.asked)

	host.asked = nil
	merged := Request{Repo: repo, Number: 1150}
	r, st, err = FindRequest(t.Context(), client, GitHub, repo, "hyp/tsk_a", &merged, "the-token")
	require.NoError(t, err)
	assert.Equal(t, 1150, r.Number)
	assert.Equal(t, RequestMerged, st.Status)
	assert.False(t, st.AutoMerge)
	assert.Equal(t, []string{"graphql #1150"}, host.asked, "a hint of the branch is read alone")

	host.asked = nil
	r, st, err = FindRequest(t.Context(), client, GitHub, repo, "", &merged, "the-token")
	require.NoError(t, err)
	assert.Equal(t, merged, r)
	assert.Equal(t, RequestMerged, st.Status)
	assert.Equal(t, []string{"graphql #1150"}, host.asked, "a request by URL needs no branch lookup")

	_, _, err = FindRequest(t.Context(), client, GitHub, repo, "hyp/tsk_c", nil, "the-token")
	require.ErrorIs(t, err, ErrNoRequest)

	host.asked = nil
	enterprise := Repo{Host: "github.company.example", Path: "team/app"}
	_, _, err = FindRequest(t.Context(), client, GitHub, enterprise, "hyp/tsk_a", nil, "the-token")
	require.ErrorIs(t, err, ErrNoRequest)
	assert.Equal(t, []string{"github.company.example/api/v3/repos/team/app/pulls?head=team:hyp/tsk_a&state=open"},
		host.asked)
}

// Scenario (issue #1168): on GitLab the merge request of a branch is its open one by source_branch, and its head
// branch and auto-merge are source_branch and merge_when_pipeline_succeeds.
func TestFindRequestOnGitLab(t *testing.T) {
	t.Parallel()

	repo := Repo{Host: "gitlab.company.example", Path: "team/platform/api"}

	list := &answering{body: `[{"iid":7,"web_url":"x"}]`}
	r, err := branchRequest(t.Context(), &http.Client{Transport: list}, GitLab, repo, "hyp/tsk_a", "the-token")
	require.NoError(t, err)
	assert.Equal(t, Request{Repo: repo, Number: 7}, r)
	assert.Equal(t, "https://gitlab.company.example/api/v4/projects/team%2Fplatform%2Fapi/merge_requests?"+
		"order_by=updated_at&per_page=1&sort=desc&source_branch=hyp%2Ftsk_a&state=opened", list.asked.URL.String())

	mr := &answering{body: `{"state":"opened","has_conflicts":false,"sha":"0123abcd","source_branch":"hyp/tsk_a",
		"merge_when_pipeline_succeeds":true,"head_pipeline":null}`}
	st, err := ReadRequest(t.Context(), &http.Client{Transport: mr}, GitLab, r, "the-token")
	require.NoError(t, err)
	assert.Equal(t, RequestState{Status: RequestOpen, Head: "0123abcd", Branch: "hyp/tsk_a", AutoMerge: true}, st)
}

// Scenario (issue #1820, P2 3): GitLab's head_pipeline populates Checks, Pending, Failing, Failed and Completed so
// green merge requests are recognized as checked and pending/failed ones are held.
func TestGitLabHeadPipelineChecks(t *testing.T) {
	t.Parallel()

	gl := Request{Repo: Repo{Host: "gitlab.company.example", Path: "team/platform/api"}, Number: 7}
	read := func(pipeline string) RequestState {
		t.Helper()

		body := `{"state":"opened","has_conflicts":false,"sha":"0123abcd","head_pipeline":` + pipeline + `}`
		st, err := ReadRequest(t.Context(), &http.Client{Transport: &answering{body: body}}, GitLab, gl, "the-token")
		require.NoError(t, err)

		return st
	}

	assert.Equal(t, RequestState{
		Status: RequestOpen, Head: "0123abcd", Checks: 1, Completed: "2026-12-03T10:05:00Z",
	}, read(`{"status":"success","finished_at":"2026-12-03T10:05:00Z"}`))

	assert.Equal(t, RequestState{
		Status: RequestOpen, Head: "0123abcd", Checks: 1, Completed: "2026-12-03T10:06:00Z",
	}, read(`{"status":"success","updated_at":"2026-12-03T10:06:00Z"}`))

	assert.Equal(t, RequestState{
		Status: RequestOpen, Head: "0123abcd", Checks: 1,
	}, read(`{"status":"success"}`))

	for _, status := range []string{"created", "pending", "running", "manual", "scheduled"} {
		assert.Equal(t, RequestState{
			Status: RequestOpen, Head: "0123abcd", Checks: 1, Pending: []string{"pipeline"},
		}, read(`{"status":"`+status+`"}`), "status %q", status)
	}

	for _, status := range []string{"failed", "canceled"} {
		assert.Equal(t, RequestState{
			Status: RequestOpen, Head: "0123abcd", Checks: 1, Failed: []string{"pipeline"}, Failing: []string{"pipeline"},
		}, read(`{"status":"`+status+`"}`), "status %q", status)
	}

	assert.Equal(t, RequestState{
		Status: RequestOpen, Head: "0123abcd",
	}, read(`null`))
}

// Scenario (issue #1887): ReadRequest reads draft status and review decision on GitHub, and draft/work_in_progress on
// GitLab, so the Work board and CLI can show the full HostedReviewState shape.
func TestReadRequestDraftAndReviewDecision(t *testing.T) {
	t.Parallel()

	ghBody := func(draft bool, decision string) string {
		return `{"data":{"repository":{"pullRequest":{"state":"OPEN","isDraft":` +
			strconv.FormatBool(draft) + `,"reviewDecision":"` + decision +
			`","mergeable":"MERGEABLE","headRefOid":"abc","commits":{"nodes":[]}}}}}`
	}

	gh := Request{Repo: Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, Number: 1887}
	for _, tc := range []struct {
		name     string
		body     string
		draft    bool
		decision ReviewDecision
	}{
		{
			name:     "draft with review required",
			body:     ghBody(true, "REVIEW_REQUIRED"),
			draft:    true,
			decision: ReviewRequired,
		},
		{
			name:     "approved",
			body:     ghBody(false, "APPROVED"),
			draft:    false,
			decision: ReviewApproved,
		},
		{
			name:     "changes requested",
			body:     ghBody(false, "CHANGES_REQUESTED"),
			draft:    false,
			decision: ReviewChangesRequested,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := ReadRequest(t.Context(), &http.Client{Transport: &answering{body: tc.body}}, GitHub, gh, "tok")
			require.NoError(t, err)
			assert.Equal(t, tc.draft, got.Draft)
			assert.Equal(t, tc.decision, got.ReviewDecision)
		})
	}

	gl := Request{Repo: Repo{Host: "gitlab.company.example", Path: "team/app"}, Number: 9}
	got, err := ReadRequest(t.Context(), &http.Client{Transport: &answering{
		body: `{"state":"opened","draft":true,"has_conflicts":false,"sha":"0123abcd","head_pipeline":null}`,
	}}, GitLab, gl, "tok")
	require.NoError(t, err)
	assert.True(t, got.Draft)

	got, err = ReadRequest(t.Context(), &http.Client{Transport: &answering{
		body: `{"state":"opened","work_in_progress":true,"has_conflicts":false,"sha":"0123abcd","head_pipeline":null}`,
	}}, GitLab, gl, "tok")
	require.NoError(t, err)
	assert.True(t, got.Draft)
}

// Scenario (issue #2101): a pull request or a repository that is gone is ErrRequestGone, so the control plane can stop
// waiting for it; an answer that says nothing of the pull request, such as a 5xx, a 429 or a timeout, is not.
func TestReadRequestSaysWhenThePullRequestIsGone(t *testing.T) {
	t.Parallel()

	r := Request{Repo: Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, Number: 2101}
	notFound := `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],
		"message":"Could not resolve to a Repository with the name 'kl3inIT/hypomnema'."}]}`

	for _, c := range []struct {
		name string
		kind Kind
		host *answering
		gone bool
	}{
		{"GitHub 404", GitHub, &answering{status: http.StatusNotFound}, true},
		{"GitHub 410", GitHub, &answering{status: http.StatusGone}, true},
		{"GitHub NOT_FOUND", GitHub, &answering{body: notFound}, true},
		{"GitLab 404", GitLab, &answering{status: http.StatusNotFound}, true},
		{"GitHub 502", GitHub, &answering{status: http.StatusBadGateway}, false},
		{"GitHub 429", GitHub, &answering{status: http.StatusTooManyRequests}, false},
		{"GitHub other error", GitHub, &answering{body: `{"data":null,"errors":[{"type":"RATE_LIMITED"}]}`}, false},
		{"timeout", GitHub, &answering{err: context.DeadlineExceeded}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			_, err := ReadRequest(t.Context(), &http.Client{Transport: c.host}, c.kind, r, "the-token")
			require.Error(t, err)
			assert.Equal(t, c.gone, errors.Is(err, ErrRequestGone), err.Error())
			assert.NotContains(t, err.Error(), "the-token")
		})
	}
}
