package githost

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// RequestStatus is where a pull request is: open, merged or closed without a merge.
type RequestStatus string

// The statuses of a pull request.
const (
	RequestOpen   RequestStatus = "open"
	RequestMerged RequestStatus = "merged"
	RequestClosed RequestStatus = "closed"
)

// ReviewDecision is the pull request's review decision on its host (Orca HostedReviewState, t3code snapshot).
type ReviewDecision string

// The review decisions of a pull request.
const (
	ReviewNone             ReviewDecision = ""
	ReviewApproved         ReviewDecision = "approved"
	ReviewChangesRequested ReviewDecision = "changes_requested"
	ReviewRequired         ReviewDecision = "review_required"
)

// RequestState is what the control plane reads of a pull request it follows (issue #1053): where it is, its head,
// whether it conflicts with its base, and the required checks of its head that failed. It is the facts pstack's
// watch-pr reads before it decides (skills/poteto-mode/scripts/watch-pr/policy.ts:59-140: merged, closed, a
// conflict, failed checks). Branch is its head branch and AutoMerge whether auto-merge is armed on it, read from
// the host rather than from a worker's summary (issue #1168), as Coder reads the head branch of a pull request
// (coderd/x/gitsync/gitsync.go:327-331).
type RequestState struct {
	Status         RequestStatus
	Draft          bool
	ReviewDecision ReviewDecision
	Head           string
	Branch         string
	AutoMerge      bool
	Conflict       bool
	Failed         []string
	// Checks counts the checks of the head a wait for its CI judges (issue #1262): on GitHub, the required ones, or
	// every one when none is required; on GitLab, the merge request's head_pipeline when one exists (issue #1820).
	// Failing names those that failed, each by its newest run. Pending names every check of the head still running,
	// required or not, as `gh pr checks --watch` without --required waits for all of them, and every workflow run of
	// the head not completed yet, by its workflow's name, a queued one before its first check run exists too (issue
	// #1456).
	Checks  int
	Pending []string
	Failing []string
	// Completed is when the last of those checks ended, as GitHub says it (a check run's completedAt, a status's
	// createdAt), RFC 3339 in UTC; "" while none ended. A rerun on the same head ends later (issue #1262, review round
	// 4).
	Completed string
	// Base is the branch it merges into, and MergeCommit the commit its merge made on it once it merged, "" before
	// (issue #1780): CI on the base at that commit, or a later one that contains it, is what a Run waits for after
	// the merge. Read on GitHub only, whose App alone tells when that CI ends.
	Base        string
	MergeCommit string
}

// ErrNoRequest says a branch has no open pull request (yet).
var ErrNoRequest = errors.New("the branch has no open pull request")

// ErrRequestGone says the host answered that the pull request, or its repository, does not exist (or is not
// visible to the token): HTTP 404 or 410, or GitHub's GraphQL error of type NOT_FOUND. An error without it, such as
// a 5xx, a 429 or a timeout, says nothing of the pull request.
var ErrRequestGone = errors.New("the pull request or its repository is gone")

// FindRequest finds and reads the pull request of branch in repo, as Coder's gitsync refreshes a chat's: a known
// request, the hint, is read first and kept unless its head branch is another one; else, or then, the branch's
// open pull request is resolved at the host and read (coderd/x/gitsync/gitsync.go:282-343). It returns
// ErrNoRequest when the branch has none open.
// An empty branch with a hint reads that exact request.
func FindRequest(ctx context.Context, client *http.Client, kind Kind, repo Repo, branch string, hint *Request,
	token string,
) (Request, RequestState, error) {
	if hint != nil {
		st, err := ReadRequest(ctx, client, kind, *hint, token)
		if err != nil {
			return Request{}, RequestState{}, err
		}

		if branch == "" || st.Branch == "" || st.Branch == branch {
			return *hint, st, nil
		}
	}

	r, err := branchRequest(ctx, client, kind, repo, branch, token)
	if err != nil {
		return Request{}, RequestState{}, err
	}

	st, err := ReadRequest(ctx, client, kind, r, token)
	if err != nil {
		return Request{}, RequestState{}, err
	}

	return r, st, nil
}

// branchRequest resolves the open pull request whose head is branch, the most recently updated: on GitHub GET
// /repos/:owner/:repo/pulls?head=owner:branch&state=open, as Coder's ResolveBranchPullRequest asks it
// (coderd/externalauth/gitprovider/github.go:207-225), under api.github.com or a GitHub Enterprise host's /api/v3;
// on GitLab GET /projects/:id/merge_requests?source_branch=branch&state=opened.
func branchRequest(ctx context.Context, client *http.Client, kind Kind, repo Repo, branch, token string,
) (Request, error) {
	if branch == "" {
		return Request{}, ErrNoRequest
	}

	var u *url.URL

	switch kind {
	case GitHub:
		owner, _, ok := strings.Cut(repo.Path, "/")
		if !ok {
			return Request{}, fmt.Errorf("%s is not owner/name", repo.Path)
		}

		u = &url.URL{Scheme: "https", Host: "api.github.com", Path: "/repos/" + repo.Path + "/pulls"}
		if repo.Host != GitHubHost {
			u = &url.URL{Scheme: "https", Host: repo.Host, Path: "/api/v3/repos/" + repo.Path + "/pulls"}
		}

		u.RawQuery = url.Values{
			"head": {owner + ":" + branch}, "state": {"open"}, "sort": {"updated"}, "direction": {"desc"},
			"per_page": {"1"},
		}.Encode()
	case GitLab:
		u = &url.URL{
			Scheme: "https", Host: repo.Host,
			Path:    "/api/v4/projects/" + repo.Path + "/merge_requests",
			RawPath: "/api/v4/projects/" + url.PathEscape(repo.Path) + "/merge_requests",
			RawQuery: url.Values{
				"source_branch": {branch}, "state": {"opened"}, "order_by": {"updated_at"}, "sort": {"desc"},
				"per_page": {"1"},
			}.Encode(),
		}
	default:
		return Request{}, fmt.Errorf("unknown kind of host %q", kind)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Request{}, fmt.Errorf("asking %s for a pull request: %w", repo.Host, err)
	}

	body, err := ask(client, req, token, repo.Host)
	if err != nil {
		return Request{}, err
	}

	var found []struct {
		Number int `json:"number"`
		IID    int `json:"iid"`
	}

	if err := json.Unmarshal(body, &found); err != nil {
		return Request{}, fmt.Errorf("reading %s's pull requests of a branch: %w", repo.Host, err)
	}

	if len(found) == 0 {
		return Request{}, ErrNoRequest
	}

	n := found[0].Number
	if kind == GitLab {
		n = found[0].IID
	}

	if n <= 0 {
		return Request{}, fmt.Errorf("%s answered a pull request without a number", repo.Host)
	}

	return Request{Repo: repo, Number: n}, nil
}

// maxRequestBytes bounds the host's answer about a pull request; one page of 100 checks is far smaller.
const maxRequestBytes = 4 << 20

// ReadRequest reads pull request r on host, of kind, with token. On GitHub it is one GraphQL query: the request's
// state, mergeable and head, and the status check rollup of its last commit with each check's isRequired, as gh
// reads it for `gh pr checks --required` (cli/cli api/query_builder.go:279-310, pkg/cmd/pr/checks/aggregate.go:38);
// a required check failed when its state or conclusion is in gh's fail or cancel bucket (ERROR, FAILURE,
// TIMED_OUT, ACTION_REQUIRED, or GitHub's spelling of canceled; aggregate.go:70-84), and a check run again counts
// by its newest run only (eliminateDuplicates, aggregate.go:96-120); its head branch is headRefName and auto-merge
// is armed when autoMergeRequest is not null, the fields gh's `pr view --json headRefName,autoMergeRequest`
// reads. On GitLab it is the merge request (GET /projects/:id/merge_requests/:iid): its state, has_conflicts, sha,
// source_branch, merge_when_pipeline_succeeds and head pipeline, which is the required check when "Pipelines must
// succeed" is on, as the worker's auto-merge step checks (githost.go, gitlab AutoMerge).
//
// As ReadIdentity, the token goes to the host alone, and no error holds what the host answered beyond its status.
func ReadRequest(ctx context.Context, client *http.Client, kind Kind, r Request, token string) (RequestState, error) {
	if token == "" {
		return RequestState{}, fmt.Errorf("reading %s: there is no token", r.Repo.Host)
	}

	var (
		req *http.Request
		err error
	)

	switch kind {
	case GitHub:
		return githubReadRequest(ctx, client, r, token)
	case GitLab:
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, (&url.URL{
			Scheme: "https", Host: r.Repo.Host,
			Path:    "/api/v4/projects/" + r.Repo.Path + "/merge_requests/" + strconv.Itoa(r.Number),
			RawPath: "/api/v4/projects/" + url.PathEscape(r.Repo.Path) + "/merge_requests/" + strconv.Itoa(r.Number),
		}).String(), nil)
	default:
		return RequestState{}, fmt.Errorf("unknown kind of host %q", kind)
	}

	if err != nil {
		return RequestState{}, fmt.Errorf("asking %s for a pull request: %w", r.Repo.Host, err)
	}

	body, err := ask(client, req, token, r.Repo.Host)
	if err != nil {
		return RequestState{}, err
	}

	return gitlabRequestState(body)
}

// githubReadRequest reads the pull request and every page of its last commit's checks, 100 a page, following the
// end cursor until there is no next page, as gh's populateStatusChecks does (cli/cli v2.104.0
// pkg/cmd/pr/checks/checks.go:257-300); ctx bounds the whole read.
func githubReadRequest(ctx context.Context, client *http.Client, r Request, token string) (RequestState, error) {
	var (
		state  RequestState
		checks []githubCheck
		runs   []string
		after  string
	)

	for page := 0; ; page++ {
		req, err := githubRequestQuery(ctx, r, after)
		if err != nil {
			return RequestState{}, fmt.Errorf("asking %s for a pull request: %w", r.Repo.Host, err)
		}

		body, err := ask(client, req, token, r.Repo.Host)
		if err != nil {
			return RequestState{}, err
		}

		got, more, running, next, err := githubRequestPage(body)
		if err != nil {
			return RequestState{}, err
		}

		// Every page answers the same check suites.
		if page == 0 {
			state, runs = got, running
		}

		checks = append(checks, more...)

		if next == "" {
			break
		}

		after = next
	}

	// The review starts when CI passes. Its own merge gate is a required status on GitHub,
	// but is neither a CI job nor a CI failure for the author to fix.
	checks = slices.DeleteFunc(checks, func(c githubCheck) bool { return c.Context == ReviewStatusContext })
	state.Failed = failedRequired(checks)
	state.Checks, state.Pending, state.Failing, state.Completed = ciOf(checks, runs)

	return state, nil
}

// ask sends req with token and returns the answer's body, as ReadIdentity sends its one request.
func ask(client *http.Client, req *http.Request, token, host string) ([]byte, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	sameOrigin := *client
	sameOrigin.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" || next.URL.Host != via[0].URL.Host || len(via) >= maxRedirects {
			return http.ErrUseLastResponse
		}

		return nil
	}

	resp, err := sameOrigin.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking %s for a pull request: %w", host, transportError(err))
	}
	defer resp.Body.Close() //nolint:errcheck // a read-only answer; nothing is left to report

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		return nil, fmt.Errorf("%s answered HTTP %d about a pull request: %w", host, resp.StatusCode, ErrRequestGone)
	default:
		return nil, fmt.Errorf("%s answered HTTP %d about a pull request", host, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRequestBytes))
	if err != nil {
		return nil, fmt.Errorf("reading %s's answer about a pull request: %w", host, transportError(err))
	}

	return body, nil
}

const githubRequestGraphQL = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      state
      isDraft
      reviewDecision
      mergeable
      headRefOid
      headRefName
      baseRefName
      mergeCommit { oid }
      autoMergeRequest { enabledAt }
      commits(last: 1) {
        nodes {
          commit {
            statusCheckRollup {
              contexts(first: 100, after: $after) {
                pageInfo { hasNextPage endCursor }
                nodes {
                  __typename
                  ... on StatusContext { context state createdAt isRequired(pullRequestNumber: $number) }
                  ... on CheckRun {
                    name status conclusion startedAt completedAt isRequired(pullRequestNumber: $number)
                    checkSuite { workflowRun { event workflow { name } } }
                  }
                }
              }
            }
            checkSuites(first: 100) { nodes { status workflowRun { workflow { name } } } }
          }
        }
      }
    }
  }
}`

// githubRequestQuery is the GraphQL request: api.github.com/graphql for github.com, /api/graphql on a GitHub
// Enterprise host, as gh sends it.
func githubRequestQuery(ctx context.Context, r Request, after string) (*http.Request, error) {
	owner, name, ok := strings.Cut(r.Repo.Path, "/")
	if !ok || strings.Contains(name, "/") {
		return nil, fmt.Errorf("%s is not owner/name", r.Repo.Path)
	}

	endpoint := "https://api.github.com/graphql"
	if r.Repo.Host != GitHubHost {
		endpoint = (&url.URL{Scheme: "https", Host: r.Repo.Host, Path: "/api/graphql"}).String()
	}

	variables := map[string]any{"owner": owner, "name": name, "number": r.Number}
	if after != "" {
		variables["after"] = after
	}

	body, err := json.Marshal(map[string]any{"query": githubRequestGraphQL, "variables": variables})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")

	return req, nil
}

// githubCheck is a CheckRun or a StatusContext of the rollup.
type githubCheck struct {
	Name        string `json:"name"`
	Context     string `json:"context"`
	State       string `json:"state"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	StartedAt   string `json:"startedAt"`
	CompletedAt string `json:"completedAt"`
	CreatedAt   string `json:"createdAt"`
	IsRequired  bool   `json:"isRequired"`
	CheckSuite  struct {
		WorkflowRun struct {
			Event    string `json:"event"`
			Workflow struct {
				Name string `json:"name"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
}

// githubCheckSuite is a check suite of the head: a workflow run's when WorkflowRun is set. A commit's read asks its
// conclusion and the run's id and page too (ReadCommit).
type githubCheckSuite struct {
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	WorkflowRun *struct {
		DatabaseID int64  `json:"databaseId"`
		URL        string `json:"url"`
		Workflow   struct {
			Name string `json:"name"`
		} `json:"workflow"`
	} `json:"workflowRun"`
}

// githubRequestPage reads one answer: the pull request's state, this page's checks, the workflows whose run on the
// head has not completed, and the cursor of the next page, "" when there is none.
func githubRequestPage(body []byte) (RequestState, []githubCheck, []string, string, error) {
	var answer struct {
		Data struct {
			Repository struct {
				PullRequest *struct {
					State          string `json:"state"`
					IsDraft        bool   `json:"isDraft"`
					ReviewDecision string `json:"reviewDecision"`
					Mergeable      string `json:"mergeable"`
					HeadRefOid     string `json:"headRefOid"`
					HeadRefName    string `json:"headRefName"`
					BaseRefName    string `json:"baseRefName"`
					MergeCommit    *struct {
						OID string `json:"oid"`
					} `json:"mergeCommit"`
					AutoMergeRequest *struct{} `json:"autoMergeRequest"`
					Commits          struct {
						Nodes []struct {
							Commit struct {
								StatusCheckRollup *struct {
									Contexts struct {
										PageInfo struct {
											HasNextPage bool   `json:"hasNextPage"`
											EndCursor   string `json:"endCursor"`
										} `json:"pageInfo"`
										Nodes []githubCheck `json:"nodes"`
									} `json:"contexts"`
								} `json:"statusCheckRollup"`
								CheckSuites struct {
									Nodes []githubCheckSuite `json:"nodes"`
								} `json:"checkSuites"`
							} `json:"commit"`
						} `json:"nodes"`
					} `json:"commits"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
	}

	if err := json.Unmarshal(body, &answer); err != nil {
		return RequestState{}, nil, nil, "", fmt.Errorf("reading GitHub's pull request: %w", err)
	}

	pr := answer.Data.Repository.PullRequest
	if len(answer.Errors) > 0 || pr == nil {
		err := fmt.Errorf("GitHub answered no pull request (%d errors)", len(answer.Errors))

		// GraphQL answers 200 with an error of type NOT_FOUND for a repository or a pull request that does not
		// exist or that the token cannot see (docs.github.com/graphql/guides/forming-calls-with-graphql).
		for _, e := range answer.Errors {
			if e.Type == "NOT_FOUND" {
				return RequestState{}, nil, nil, "", fmt.Errorf("%w: %w", err, ErrRequestGone)
			}
		}

		return RequestState{}, nil, nil, "", err
	}

	state := RequestState{
		Draft: pr.IsDraft, Head: pr.HeadRefOid, Branch: pr.HeadRefName, Conflict: pr.Mergeable == "CONFLICTING",
		AutoMerge: pr.AutoMergeRequest != nil, Base: pr.BaseRefName,
	}

	switch pr.ReviewDecision {
	case "APPROVED":
		state.ReviewDecision = ReviewApproved
	case "CHANGES_REQUESTED":
		state.ReviewDecision = ReviewChangesRequested
	case "REVIEW_REQUIRED":
		state.ReviewDecision = ReviewRequired
	}

	switch pr.State {
	case "MERGED":
		state.Status = RequestMerged
		if pr.MergeCommit != nil {
			state.MergeCommit = pr.MergeCommit.OID
		}
	case "CLOSED":
		state.Status = RequestClosed
	default:
		state.Status = RequestOpen
	}

	var (
		checks  []githubCheck
		running []string
		next    string
	)

	for _, n := range pr.Commits.Nodes {
		running = append(running, runningWorkflows(n.Commit.CheckSuites.Nodes)...)

		if rollup := n.Commit.StatusCheckRollup; rollup != nil {
			checks = append(checks, rollup.Contexts.Nodes...)

			if rollup.Contexts.PageInfo.HasNextPage && rollup.Contexts.PageInfo.EndCursor != "" {
				next = rollup.Contexts.PageInfo.EndCursor
			}
		}
	}

	return state, checks, running, next, nil
}

// runningWorkflows names the workflows whose run on the head has not completed (issue #1456): a check suite of a
// workflow run whose status is not COMPLETED (QUEUED, IN_PROGRESS, REQUESTED, WAITING or PENDING, gh's run
// statuses, pkg/cmd/run/shared/shared.go:26-31), which `gh run watch` waits for until it is completed
// (pkg/cmd/run/watch/watch.go:162). A queued run has its suite before any of its check runs exists. A suite
// without a workflow run is another App's, which GitHub makes QUEUED for every App with the checks permission and
// which stays so when the App never runs one: it is not waited for.
func runningWorkflows(suites []githubCheckSuite) []string {
	var running []string

	for _, s := range suites {
		if s.WorkflowRun != nil && s.Status != "COMPLETED" {
			running = append(running, s.WorkflowRun.Workflow.Name)
		}
	}

	return running
}

// failedRequired names the required checks that failed, each check by its newest run (gh's eliminateDuplicates
// and fail and cancel buckets, aggregate.go:38-120).
func failedRequired(checks []githubCheck) []string {
	started := func(c githubCheck) string {
		if c.StartedAt != "" {
			return c.StartedAt
		}

		return c.CreatedAt
	}

	// RFC 3339 times in UTC, as GitHub gives them, sort as strings.
	slices.SortStableFunc(checks, func(a, b githubCheck) int { return strings.Compare(started(b), started(a)) })

	seen := map[string]bool{}

	var failed []string

	for _, c := range checks {
		key := checkKey(c)

		if seen[key] {
			continue
		}

		seen[key] = true

		state := c.State
		if state == "" && c.Status == "COMPLETED" {
			state = c.Conclusion
		}

		name := c.Name
		if name == "" {
			name = c.Context
		}

		switch state {
		case "ERROR", "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "CANCELLED": //nolint:misspell // GitHub's value
			if c.IsRequired {
				failed = append(failed, name)
			}
		}
	}

	slices.Sort(failed)

	return failed
}

// ciOf is what a wait for the head's CI reads of its checks and of its workflow runs not completed (running): how
// many checks it judges, which are pending and which failed, each check by its newest run, in gh's buckets
// (aggregate.go:38-120): a check run not COMPLETED or a status PENDING or EXPECTED is pending; a failure, an error,
// a time-out, an action required or a cancel fails. The required checks are judged, or every check when none is
// required. Every check of the head is waited for, as `gh pr checks --watch` without --required waits (checks.go:
// 218, counts.Pending over all of them), and every running workflow: a required check whose job waits for others
// has no check run until they end, so the required ones alone may all be green while the rest of the CI runs
// (issue #1456).
func ciOf(checks []githubCheck, running []string) (int, []string, []string, string) {
	newest := newestRuns(checks)

	looked := make([]githubCheck, 0, len(newest))
	for _, c := range newest {
		if c.IsRequired {
			looked = append(looked, c)
		}
	}

	if len(looked) == 0 {
		looked = newest
	}

	var (
		pending   = slices.Clone(running)
		failing   []string
		completed string
	)

	for _, c := range newest {
		if checkPending(c) {
			pending = append(pending, checkName(c))
		}
	}

	for _, c := range looked {
		if checkPending(c) {
			continue
		}

		state := c.State
		if c.Context == "" {
			state = c.Conclusion
		}

		switch state {
		case "ERROR", "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "CANCELLED": //nolint:misspell // GitHub's value
			failing = append(failing, checkName(c))
		}

		ended := c.CompletedAt
		if c.Context != "" {
			ended = c.CreatedAt
		}

		// RFC 3339 times in UTC, as GitHub gives them, compare as strings.
		completed = max(completed, ended)
	}

	slices.Sort(pending)
	pending = slices.Compact(pending)
	slices.Sort(failing)

	return len(looked), pending, failing, completed
}

// checkName is a check's name: a check run's, or a status's context.
func checkName(c githubCheck) string {
	if c.Name == "" {
		return c.Context
	}

	return c.Name
}

// checkPending says a check has not ended: a check run not COMPLETED or without a conclusion, or a status PENDING,
// EXPECTED or without a state (gh's pending bucket, aggregate.go:38-120).
func checkPending(c githubCheck) bool {
	if c.Context == "" {
		return c.Status != "COMPLETED" || c.Conclusion == ""
	}

	switch c.State {
	case "PENDING", "EXPECTED", "":
		return true
	}

	return false
}

// checkKey is a check's identity across its runs: a status's context, or a check run's name with its workflow and
// the event that ran it (gh's eliminateDuplicates, aggregate.go:96-120).
func checkKey(c githubCheck) string {
	if c.Context != "" {
		return "context:" + c.Context
	}

	return "check:" + c.Name + "/" + c.CheckSuite.WorkflowRun.Workflow.Name + "/" + c.CheckSuite.WorkflowRun.Event
}

// newestRuns keeps each check's newest run (gh's eliminateDuplicates, aggregate.go:96-120).
func newestRuns(checks []githubCheck) []githubCheck {
	started := func(c githubCheck) string {
		if c.StartedAt != "" {
			return c.StartedAt
		}

		return c.CreatedAt
	}

	sorted := slices.Clone(checks)
	// RFC 3339 times in UTC, as GitHub gives them, sort as strings.
	slices.SortStableFunc(sorted, func(a, b githubCheck) int { return strings.Compare(started(b), started(a)) })

	seen := map[string]bool{}
	out := make([]githubCheck, 0, len(sorted))

	for _, c := range sorted {
		key := checkKey(c)

		if !seen[key] {
			seen[key] = true
			out = append(out, c)
		}
	}

	return out
}

func gitlabRequestState(body []byte) (RequestState, error) {
	var mr struct {
		State          string `json:"state"`
		Draft          bool   `json:"draft"`
		WorkInProgress bool   `json:"work_in_progress"`
		HasConflicts   bool   `json:"has_conflicts"`
		SHA            string `json:"sha"`
		SourceBranch   string `json:"source_branch"`
		AutoMerge      bool   `json:"merge_when_pipeline_succeeds"`
		HeadPipeline   *struct {
			Status     string `json:"status"`
			FinishedAt string `json:"finished_at"`
			UpdatedAt  string `json:"updated_at"`
		} `json:"head_pipeline"`
	}

	if err := json.Unmarshal(body, &mr); err != nil {
		return RequestState{}, fmt.Errorf("reading GitLab's merge request: %w", err)
	}

	state := RequestState{
		Draft: mr.Draft || mr.WorkInProgress, Head: mr.SHA, Branch: mr.SourceBranch, AutoMerge: mr.AutoMerge,
		Conflict: mr.HasConflicts,
	}

	switch mr.State {
	case "merged":
		state.Status = RequestMerged
	case "closed":
		state.Status = RequestClosed
	default:
		state.Status = RequestOpen
	}

	if mr.HeadPipeline != nil && mr.HeadPipeline.Status != "" {
		state.Checks = 1

		switch mr.HeadPipeline.Status {
		case "success":
			state.Completed = cmp.Or(mr.HeadPipeline.FinishedAt, mr.HeadPipeline.UpdatedAt)
		case "failed", "canceled":
			state.Failed = []string{"pipeline"}
			state.Failing = []string{"pipeline"}
			state.Completed = cmp.Or(mr.HeadPipeline.FinishedAt, mr.HeadPipeline.UpdatedAt)
		default:
			state.Pending = []string{"pipeline"}
		}
	}

	return state, nil
}
