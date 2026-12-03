package githost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// CommitCI is what the CI of one commit says, read on GitHub (issue #1780): each check of the commit by its identity
// across runs (checkKey), and each workflow run of the commit. Pending names the checks and workflow runs still going;
// the commit's CI has ended when it is empty. A check's runs are judged by the newest one that was not canceled, so a
// canceled rerun neither hides a failure nor a pass (review round 1 of PR #1783, as OpenClaw's waiter lets canceled
// runs pass once a green one exists, skills/github/SKILL.md:171): Failing names the checks whose run failed, timed
// out or needs an action, Passed those whose run passed or was skipped, Canceled those all of whose runs were
// canceled, which a concurrency group does to the run a newer commit superseded. A workflow run that ended badly with
// no check that says so is failing by its workflow's name, and one that ended with no check at all is judged by its
// own conclusion.
type CommitCI struct {
	Pending  []string
	Failing  []string
	Canceled []string
	Passed   []string
	Runs     []WorkflowRun
}

// WorkflowRun is a workflow's run on a commit: its workflow's name, GitHub's id of the run, its page and its
// conclusion in GitHub's words (SUCCESS, FAILURE…), "" while it runs.
type WorkflowRun struct {
	Name       string
	ID         int64
	URL        string
	Conclusion string
}

const githubCommitGraphQL = `query($owner: String!, $name: String!, $oid: GitObjectID!, $after: String,
  $suitesAfter: String) {
  repository(owner: $owner, name: $name) {
    object(oid: $oid) {
      ... on Commit {
        statusCheckRollup {
          contexts(first: 100, after: $after) {
            pageInfo { hasNextPage endCursor }
            nodes {
              __typename
              ... on StatusContext { context state createdAt }
              ... on CheckRun {
                name status conclusion startedAt completedAt
                checkSuite { workflowRun { event workflow { name } } }
              }
            }
          }
        }
        checkSuites(first: 100, after: $suitesAfter) {
          pageInfo { hasNextPage endCursor }
          nodes { status conclusion workflowRun { databaseId url workflow { name } } }
        }
      }
    }
  }
}`

// ReadCommit reads the CI of commit sha of repo on GitHub with token: the status check rollup of the commit and its
// check suites, every page of each, 100 a page, as ReadRequest reads a pull request's head (gh's buckets,
// aggregate.go:38-120), without isRequired, which only a pull request has, so every check is judged. A workflow run
// not completed is pending, as `gh run watch` waits for it (pkg/cmd/run/watch/watch.go:162); a suite with no workflow
// run is another App's, which GitHub leaves QUEUED for ever when the App runs nothing, and is not waited for.
func ReadCommit(ctx context.Context, client *http.Client, repo Repo, sha, token string) (CommitCI, error) {
	if token == "" {
		return CommitCI{}, fmt.Errorf("reading %s: there is no token", repo.Host)
	}

	var (
		checks []githubCheck
		suites []githubCheckSuite
		// Each connection is followed by its own cursor; once one has no next page its nodes are not taken again.
		after, suitesAfter     string
		checksDone, suitesDone bool
	)

	for !checksDone || !suitesDone {
		req, err := githubCommitQuery(ctx, repo, sha, after, suitesAfter)
		if err != nil {
			return CommitCI{}, fmt.Errorf("asking %s for a commit's checks: %w", repo.Host, err)
		}

		body, err := ask(client, req, token, repo.Host)
		if err != nil {
			return CommitCI{}, err
		}

		page, err := githubCommitPage(body)
		if err != nil {
			return CommitCI{}, err
		}

		if !checksDone {
			checks = append(checks, page.checks...)
			after, checksDone = page.checksNext, page.checksNext == ""
		}

		if !suitesDone {
			suites = append(suites, page.suites...)
			suitesAfter, suitesDone = page.suitesNext, page.suitesNext == ""
		}
	}

	return commitCIOf(checks, suites), nil
}

// failed says a check's state or conclusion is in gh's fail bucket, a cancel aside (aggregate.go:70-84), or a
// workflow run's conclusion is a failure to start.
func failed(state string) bool {
	switch state {
	case "ERROR", "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE":
		return true
	}

	return false
}

const canceledState = "CANCELLED" //nolint:misspell // GitHub's value

// commitCIOf judges a commit's checks and check suites (CommitCI).
func commitCIOf(checks []githubCheck, suites []githubCheckSuite) CommitCI {
	started := func(c githubCheck) string { return cmpOr(c.StartedAt, c.CreatedAt) }

	sorted := slices.Clone(checks)
	// RFC 3339 times in UTC, as GitHub gives them, sort as strings: newest first.
	slices.SortStableFunc(sorted, func(a, b githubCheck) int { return strings.Compare(started(b), started(a)) })

	runs := map[string][]githubCheck{}

	var keys []string

	for _, c := range sorted {
		k := checkKey(c)
		if runs[k] == nil {
			keys = append(keys, k)
		}

		runs[k] = append(runs[k], c)
	}

	var ci CommitCI

	// What the checks of each workflow said: some ended, one failed.
	ended, failing := map[string]bool{}, map[string]bool{}

	for _, k := range keys {
		of := runs[k]
		name, workflow := checkName(of[0]), of[0].CheckSuite.WorkflowRun.Workflow.Name

		if checkPending(of[0]) {
			ci.Pending = append(ci.Pending, name)

			continue
		}

		ended[workflow] = true

		// The newest run that was not canceled judges the check; a check all of whose runs were is canceled.
		judged := ""

		for _, c := range of {
			state := c.State
			if c.Context == "" {
				state = c.Conclusion
			}

			if !checkPending(c) && state != canceledState {
				judged = state

				break
			}
		}

		switch {
		case judged == "":
			ci.Canceled = append(ci.Canceled, name)
		case failed(judged):
			ci.Failing = append(ci.Failing, name)
			failing[workflow] = true
		default:
			ci.Passed = append(ci.Passed, name)
		}
	}

	for _, s := range suites {
		if s.WorkflowRun == nil {
			continue
		}

		name := s.WorkflowRun.Workflow.Name

		conclusion := s.Conclusion
		if s.Status != "COMPLETED" {
			conclusion = ""
		}

		ci.Runs = append(ci.Runs, WorkflowRun{Name: name, ID: s.WorkflowRun.DatabaseID, URL: s.WorkflowRun.URL,
			Conclusion: conclusion})

		switch {
		case conclusion == "":
			ci.Pending = append(ci.Pending, name)
		case failed(conclusion) && !failing[name]:
			// A run that ended badly while none of its checks says so (a failure to start, a job that never ran).
			ci.Failing = append(ci.Failing, name)
		case ended[name]:
			// Its checks have judged it.
		case conclusion == canceledState:
			ci.Canceled = append(ci.Canceled, name)
		case !failed(conclusion):
			ci.Passed = append(ci.Passed, name)
		}
	}

	for _, names := range []*[]string{&ci.Pending, &ci.Failing, &ci.Canceled, &ci.Passed} {
		slices.Sort(*names)
		*names = slices.Compact(*names)
	}

	slices.SortStableFunc(ci.Runs, func(a, b WorkflowRun) int { return strings.Compare(a.Name, b.Name) })

	return ci
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// githubCommitQuery is the GraphQL request for a commit's checks, as githubRequestQuery is a pull request's, with the
// cursor of each connection.
func githubCommitQuery(ctx context.Context, repo Repo, sha, after, suitesAfter string) (*http.Request, error) {
	owner, name, ok := strings.Cut(repo.Path, "/")
	if !ok || strings.Contains(name, "/") {
		return nil, fmt.Errorf("%s is not owner/name", repo.Path)
	}

	endpoint := "https://api.github.com/graphql"
	if repo.Host != GitHubHost {
		endpoint = (&url.URL{Scheme: "https", Host: repo.Host, Path: "/api/graphql"}).String()
	}

	variables := map[string]any{"owner": owner, "name": name, "oid": sha}
	if after != "" {
		variables["after"] = after
	}

	if suitesAfter != "" {
		variables["suitesAfter"] = suitesAfter
	}

	body, err := json.Marshal(map[string]any{"query": githubCommitGraphQL, "variables": variables})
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

// commitPage is one answer about a commit: its checks and check suites on this page, and the cursor of the next page
// of each, "" when there is none.
type commitPage struct {
	checks                 []githubCheck
	suites                 []githubCheckSuite
	checksNext, suitesNext string
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

func (p pageInfo) next() string {
	if p.HasNextPage {
		return p.EndCursor
	}

	return ""
}

// githubCommitPage reads one answer about a commit.
func githubCommitPage(body []byte) (commitPage, error) {
	var answer struct {
		Data struct {
			Repository struct {
				Object *struct {
					StatusCheckRollup *struct {
						Contexts struct {
							PageInfo pageInfo      `json:"pageInfo"`
							Nodes    []githubCheck `json:"nodes"`
						} `json:"contexts"`
					} `json:"statusCheckRollup"`
					CheckSuites *struct {
						PageInfo pageInfo           `json:"pageInfo"`
						Nodes    []githubCheckSuite `json:"nodes"`
					} `json:"checkSuites"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}

	if err := json.Unmarshal(body, &answer); err != nil {
		return commitPage{}, fmt.Errorf("reading GitHub's commit: %w", err)
	}

	commit := answer.Data.Repository.Object
	if len(answer.Errors) > 0 || commit == nil || commit.CheckSuites == nil {
		return commitPage{}, fmt.Errorf("GitHub answered no commit (%d errors)", len(answer.Errors))
	}

	page := commitPage{suites: commit.CheckSuites.Nodes, suitesNext: commit.CheckSuites.PageInfo.next()}

	if rollup := commit.StatusCheckRollup; rollup != nil {
		page.checks, page.checksNext = rollup.Contexts.Nodes, rollup.Contexts.PageInfo.next()
	}

	return page, nil
}

// CommitContains says whether commit head of repo contains commit base, read on GitHub with token: the comparison
// base...head (GET /repos/{owner}/{repo}/compare/{base}...{head}) is "identical" or "ahead" when head is base or
// one of its descendants, "behind" or "diverged" otherwise. One commit is asked, as the answer lists the commits.
func CommitContains(ctx context.Context, client *http.Client, repo Repo, base, head, token string) (bool, error) {
	if token == "" {
		return false, fmt.Errorf("reading %s: there is no token", repo.Host)
	}

	if strings.EqualFold(base, head) {
		return true, nil
	}

	if !commitID(base) || !commitID(head) {
		return false, fmt.Errorf("%q or %q is not a commit", base, head)
	}

	u := &url.URL{Scheme: "https", Host: "api.github.com", Path: "/repos/" + repo.Path + "/compare/" + base + "..." + head}
	if repo.Host != GitHubHost {
		u = &url.URL{Scheme: "https", Host: repo.Host, Path: "/api/v3/repos/" + repo.Path + "/compare/" + base + "..." +
			head}
	}

	u.RawQuery = url.Values{"per_page": {"1"}}.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false, fmt.Errorf("asking %s to compare commits: %w", repo.Host, err)
	}

	body, err := ask(client, req, token, repo.Host)
	if err != nil {
		return false, err
	}

	var compared struct {
		Status string `json:"status"`
	}

	if err := json.Unmarshal(body, &compared); err != nil {
		return false, fmt.Errorf("reading %s's comparison of commits: %w", repo.Host, err)
	}

	return compared.Status == "identical" || compared.Status == "ahead", nil
}

// BranchHead is the commit branch of repo is at, read on GitHub with token (GET /repos/{owner}/{repo}/branches/
// {branch}, its commit.sha).
func BranchHead(ctx context.Context, client *http.Client, repo Repo, branch, token string) (string, error) {
	if token == "" {
		return "", fmt.Errorf("reading %s: there is no token", repo.Host)
	}

	if branch == "" || strings.Contains(branch, "..") {
		return "", fmt.Errorf("%q is not a branch", branch)
	}

	u := &url.URL{Scheme: "https", Host: "api.github.com", Path: "/repos/" + repo.Path + "/branches/" + branch}
	if repo.Host != GitHubHost {
		u = &url.URL{Scheme: "https", Host: repo.Host, Path: "/api/v3/repos/" + repo.Path + "/branches/" + branch}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", fmt.Errorf("asking %s for a branch: %w", repo.Host, err)
	}

	body, err := ask(client, req, token, repo.Host)
	if err != nil {
		return "", err
	}

	var got struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}

	if err := json.Unmarshal(body, &got); err != nil {
		return "", fmt.Errorf("reading %s's branch: %w", repo.Host, err)
	}

	if !commitID(got.Commit.SHA) {
		return "", fmt.Errorf("%s answered branch %s without its commit", repo.Host, branch)
	}

	return got.Commit.SHA, nil
}

// commitID says whether s can be a commit's id: 7 to 64 hex digits.
func commitID(s string) bool {
	return len(s) >= 7 && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F')
	})
}
