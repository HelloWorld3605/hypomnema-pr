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

// CommitCI is what the CI of one commit says, read on GitHub (issue #1780): the checks of the commit as a wait for a
// pull request's CI judges them when none is required (ciOf), and the workflow runs of the commit. A commit's CI has
// ended when Pending is empty.
type CommitCI struct {
	Checks  int
	Pending []string
	// Failing names the checks that failed, timed out or need an action; Canceled those that were canceled, which
	// a concurrency group does to a run a newer commit superseded.
	Failing  []string
	Canceled []string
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

const githubCommitGraphQL = `query($owner: String!, $name: String!, $oid: GitObjectID!, $after: String) {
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
        checkSuites(first: 100) {
          nodes { status conclusion workflowRun { databaseId url workflow { name } } }
        }
      }
    }
  }
}`

// ReadCommit reads the CI of commit sha of repo on GitHub with token: the status check rollup of the commit and its
// check suites, every page, as ReadRequest reads a pull request's head (the same buckets of gh's, aggregate.go:
// 38-120), without isRequired, which only a pull request has, so every check is judged. A workflow run not completed
// is pending, as `gh run watch` waits for it (pkg/cmd/run/watch/watch.go:162).
func ReadCommit(ctx context.Context, client *http.Client, repo Repo, sha, token string) (CommitCI, error) {
	if token == "" {
		return CommitCI{}, fmt.Errorf("reading %s: there is no token", repo.Host)
	}

	var (
		checks []githubCheck
		suites []githubCheckSuite
		after  string
	)

	for page := 0; ; page++ {
		req, err := githubCommitQuery(ctx, repo, sha, after)
		if err != nil {
			return CommitCI{}, fmt.Errorf("asking %s for a commit's checks: %w", repo.Host, err)
		}

		body, err := ask(client, req, token, repo.Host)
		if err != nil {
			return CommitCI{}, err
		}

		more, ofCommit, next, err := githubCommitPage(body)
		if err != nil {
			return CommitCI{}, err
		}

		// Every page answers the same check suites.
		if page == 0 {
			suites = ofCommit
		}

		checks = append(checks, more...)

		if next == "" {
			break
		}

		after = next
	}

	var ci CommitCI

	ci.Checks, ci.Pending, ci.Failing, _ = ciOf(checks, runningWorkflows(suites))

	// A canceled check is not a failure of the code: it is told apart, as OpenClaw's waiter ignores canceled runs
	// because concurrency groups cancel superseded ones (skills/github/SKILL.md:171).
	failing := ci.Failing[:0:0]

	for _, name := range ci.Failing {
		if canceled(newestRuns(checks), name) {
			ci.Canceled = append(ci.Canceled, name)
		} else {
			failing = append(failing, name)
		}
	}

	ci.Failing = failing

	for _, s := range suites {
		if s.WorkflowRun == nil {
			continue
		}

		conclusion := s.Conclusion
		if s.Status != "COMPLETED" {
			conclusion = ""
		}

		ci.Runs = append(ci.Runs, WorkflowRun{
			Name: s.WorkflowRun.Workflow.Name, ID: s.WorkflowRun.DatabaseID, URL: s.WorkflowRun.URL,
			Conclusion: conclusion,
		})
	}

	slices.SortStableFunc(ci.Runs, func(a, b WorkflowRun) int { return strings.Compare(a.Name, b.Name) })

	return ci, nil
}

// canceled says the newest run of the check named name was canceled.
func canceled(newest []githubCheck, name string) bool {
	for _, c := range newest {
		if checkName(c) != name || checkPending(c) {
			continue
		}

		state := c.State
		if c.Context == "" {
			state = c.Conclusion
		}

		if state == "CANCELLED" { //nolint:misspell // GitHub's value
			return true
		}
	}

	return false
}

// githubCommitQuery is the GraphQL request for a commit's checks, as githubRequestQuery is a pull request's.
func githubCommitQuery(ctx context.Context, repo Repo, sha, after string) (*http.Request, error) {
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

// githubCommitPage reads one answer about a commit: this page's checks, the commit's check suites, and the cursor of
// the next page, "" when there is none.
func githubCommitPage(body []byte) ([]githubCheck, []githubCheckSuite, string, error) {
	var answer struct {
		Data struct {
			Repository struct {
				Object *struct {
					StatusCheckRollup *struct {
						Contexts struct {
							PageInfo struct {
								HasNextPage bool   `json:"hasNextPage"`
								EndCursor   string `json:"endCursor"`
							} `json:"pageInfo"`
							Nodes []githubCheck `json:"nodes"`
						} `json:"contexts"`
					} `json:"statusCheckRollup"`
					CheckSuites *struct {
						Nodes []githubCheckSuite `json:"nodes"`
					} `json:"checkSuites"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}

	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, nil, "", fmt.Errorf("reading GitHub's commit: %w", err)
	}

	commit := answer.Data.Repository.Object
	if len(answer.Errors) > 0 || commit == nil || commit.CheckSuites == nil {
		return nil, nil, "", fmt.Errorf("GitHub answered no commit (%d errors)", len(answer.Errors))
	}

	var (
		checks []githubCheck
		next   string
	)

	if rollup := commit.StatusCheckRollup; rollup != nil {
		checks = rollup.Contexts.Nodes

		if rollup.Contexts.PageInfo.HasNextPage && rollup.Contexts.PageInfo.EndCursor != "" {
			next = rollup.Contexts.PageInfo.EndCursor
		}
	}

	return checks, commit.CheckSuites.Nodes, next, nil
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

// commitID says whether s can be a commit's id: 7 to 64 hex digits.
func commitID(s string) bool {
	return len(s) >= 7 && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F')
	})
}
