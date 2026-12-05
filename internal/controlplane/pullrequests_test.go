package controlplane

import (
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Scenario (issues #1053, #1168): a pull request on a Task's branch is read at its host with the token of its
// repository's Connection, the one its worker was given: the evidence's pull request is of that branch, and
// GitHub's GraphQL answer says auto-merge is armed and names a required check that failed. A repository without a
// token is not asked at all: the control plane cannot follow its pull request (issue #1053, review round 2), and
// says so.
func TestAFollowedPullRequestIsReadWithItsRepositorysToken(t *testing.T) {
	t.Parallel()

	plain, _, _ := tokensWorld(t, true)
	ctx := t.Context()

	hosts := &fakeHosts{users: map[string]string{
		"ghp_octo": `{"data":{"repository":{"pullRequest":{"state":"OPEN","mergeable":"MERGEABLE",
			"headRefOid":"b5abccde","headRefName":"hyp/tsk_a","autoMergeRequest":{"enabledAt":"2026-11-25T10:00:00Z"},
			"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[
			{"__typename":"CheckRun","name":"Required","status":"COMPLETED","conclusion":"FAILURE",
			 "startedAt":"2026-11-22T10:00:00Z","isRequired":true},
			{"__typename":"StatusContext","context":"hypomnema/review","state":"FAILURE",
			 "createdAt":"2026-11-22T10:10:00Z","isRequired":true}]}}}}]}}}}}`,
	}}
	tokens, _ := withIdentities(plain, hosts)

	repo := githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}
	hint := githost.Request{Repo: repo, Number: 1054}
	f := orchestration.FollowedRequest{Kind: githost.GitHub, Repo: repo, Branch: "hyp/tsk_a", Hint: &hint}

	follower := tokens.pullRequests("", slog.New(slog.DiscardHandler))

	_, _, err := follower.ReadPullRequest(ctx, f)
	require.ErrorIs(t, err, orchestration.ErrCannotFollow, "no token, no read: the control plane cannot follow it")
	assert.Empty(t, hosts.askedSoFar())

	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, "default", "ghp_octo", nil))

	r, st, err := follower.ReadPullRequest(ctx, f)
	require.NoError(t, err)
	assert.Equal(t, hint, r)
	assert.Equal(t, githost.RequestState{
		Status: githost.RequestOpen, Head: "b5abccde", Branch: "hyp/tsk_a", AutoMerge: true, Failed: []string{"Required"},
		Checks: 1, Failing: []string{"Required"},
	}, st)
	assert.Contains(t, hosts.askedSoFar(), "api.github.com/graphql ghp_octo")
}

// Scenario (issues #1279, #1937): the `hypomnema/review` status is posted with the token of its repository's Connection, the one
// its pull request is read with, and links the Task that decided it on the control plane's page. A repository
// without a token is not asked at all: nothing is posted there.
func TestAReviewStatusIsPostedWithItsRepositorysToken(t *testing.T) {
	t.Parallel()

	plain, _, _ := tokensWorld(t, true)
	ctx := t.Context()

	hosts := &fakeHosts{users: map[string]string{"ghp_octo": `{"id":1}`}}
	tokens, _ := withIdentities(plain, hosts)
	host := tokens.pullRequests("https://hypomnema.example", slog.New(slog.DiscardHandler)).ReviewStatusHost()

	const sha = "0c6ca51b4e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b"

	repo := githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}
	status := orchestration.ReviewStatus{
		PullRequest: "https://github.com/kl3inIT/hypomnema/pull/1279", Kind: githost.GitHub,
		Request: githost.Request{Repo: repo, Number: 1279}, Head: sha, State: githost.StatusSuccess,
		Description: "correct: reviewed by Task tsk_r", TaskID: "tsk_r",
	}

	require.ErrorIs(t, host.Post(ctx, status), orchestration.ErrCannotFollow, "no token, nothing posted")
	_, err := host.Read(ctx, githost.GitHub, status.Request)
	require.ErrorIs(t, err, orchestration.ErrCannotFollow)
	assert.Empty(t, hosts.askedSoFar())

	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, "default", "ghp_octo", nil))
	require.NoError(t, host.Post(ctx, status))
	assert.Contains(t, hosts.askedSoFar(), "api.github.com/repos/kl3inIT/hypomnema/statuses/"+sha+" ghp_octo")
	assert.JSONEq(t, `{"state":"success","context":"hypomnema/review","description":"correct: reviewed by Task tsk_r",
		"target_url":"https://hypomnema.example/team?task=tsk_r"}`, hosts.lastBody())
}

// Scenario (issue #2101, review round 2 of PR #2103): the owner's GitHub App covers the repository, and GitHub
// answers 503 when the control plane asks it for an installation token; no Connection holds a token for the
// repository. The read fails with what GitHub answered, which says nothing of the pull request, not with
// ErrCannotFollow, which counts toward marking it unreadable.
func TestATokenTheAppFailsToMakeIsNotAMissingToken(t *testing.T) {
	t.Parallel()

	w := newAppWorld(t)
	resp, _ := w.register()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	w.install()

	w.gh.Refuse(fmt.Sprintf("/app/installations/%d/access_tokens", githubapptest.Installation),
		http.StatusServiceUnavailable)

	tokens := connections{svc: w.svc, vault: w.vault, app: w.app}
	repo := githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}
	hint := githost.Request{Repo: repo, Number: 1262}

	_, _, err := tokens.pullRequests("", slog.New(slog.DiscardHandler)).ReadPullRequest(t.Context(),
		orchestration.FollowedRequest{Kind: githost.GitHub, Repo: repo, Hint: &hint})
	require.Error(t, err)
	require.NotErrorIs(t, err, orchestration.ErrCannotFollow, "the App's token failed to be made: %v", err)
	assert.NotErrorIs(t, err, githost.ErrRequestGone)
}
