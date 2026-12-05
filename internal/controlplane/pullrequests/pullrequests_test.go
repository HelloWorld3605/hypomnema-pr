package pullrequests

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeApp struct {
	covered bool
	req     githost.Request
	state   githost.RequestState
	err     error
}

func (a *fakeApp) FindRequest(_ context.Context, _ githost.Kind, _ githost.Repo, _ string, _ *githost.Request,
) (githost.Request, githost.RequestState, bool, error) {
	return a.req, a.state, a.covered, a.err
}

func (a *fakeApp) ReadMergedCI(_ context.Context) error { return nil }

func TestReadPullRequestPrefersGitHubAppWhenCovered(t *testing.T) {
	t.Parallel()

	repo := githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}
	hint := githost.Request{Repo: repo, Number: 42}
	wantState := githost.RequestState{Status: githost.RequestMerged, Base: "main", MergeCommit: "abc123"}

	calledFallback := false
	f := New(nil, &fakeApp{covered: true, req: hint, state: wantState},
		func(context.Context, githost.Repo) (*http.Client, string, error) {
			calledFallback = true
			return nil, "", errors.New("unexpected fallback")
		}, "", nil)

	gotReq, gotState, err := f.ReadPullRequest(t.Context(), orchestration.FollowedRequest{
		Kind: githost.GitHub, Repo: repo, Branch: "hyp/tsk_1", Hint: &hint,
	})
	require.NoError(t, err)
	assert.False(t, calledFallback)
	assert.Equal(t, hint, gotReq)
	assert.Equal(t, wantState, gotState)
}

func TestHideTokenScrubsTokenFromErrors(t *testing.T) {
	t.Parallel()

	err := hideToken(errors.New("upstream failed with ghp_secret123 in body"), "ghp_secret123")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "ghp_secret123")
	assert.Contains(t, err.Error(), "[token]")

	orig := errors.New("plain error")
	assert.Same(t, orig, hideToken(orig, "ghp_secret123"))
	assert.NoError(t, hideToken(nil, "ghp_secret123"))
}

func TestReadPullRequestClearsMergeCommitWithoutApp(t *testing.T) {
	t.Parallel()

	repo := githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}
	hint := githost.Request{Repo: repo, Number: 42}

	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			body := `{"data":{"repository":{"pullRequest":{"state":"MERGED","mergeable":"UNKNOWN",` +
				`"headRefOid":"b5abccde","headRefName":"hyp/tsk_1","baseRefName":"main",` +
				`"mergeCommit":{"oid":"cafebabe"},"commits":{"nodes":[]}}}}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     http.Header{"Content-Type": []string{"application/json"}},
			}, nil
		}),
	}
	f := New(nil, nil, func(context.Context, githost.Repo) (*http.Client, string, error) {
		return client, "ghp_secret123", nil
	}, "", nil)

	gotReq, gotState, err := f.ReadPullRequest(t.Context(), orchestration.FollowedRequest{
		Kind: githost.GitHub, Repo: repo, Branch: "hyp/tsk_1", Hint: &hint,
	})
	require.NoError(t, err)
	assert.Equal(t, hint, gotReq)
	assert.Equal(t, githost.RequestMerged, gotState.Status)
	assert.Empty(t, gotState.Base)
	assert.Empty(t, gotState.MergeCommit)
}

func TestReviewStatusHostUsesReviewContextOnGitLab(t *testing.T) {
	t.Parallel()

	var gotPath, gotBody string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			body, _ := io.ReadAll(r.Body)
			gotBody = string(body)
			return &http.Response{
				StatusCode: http.StatusCreated,
				Body:       io.NopCloser(strings.NewReader(`{"id":1}`)),
				Header:     http.Header{"Content-Type": []string{"application/json"}},
			}, nil
		}),
	}

	f := New(nil, nil, func(context.Context, githost.Repo) (*http.Client, string, error) {
		return client, "glpat_tok", nil
	}, "https://hyp.example", nil)

	host := f.ReviewStatusHost()
	repo := githost.Repo{Host: "gitlab.example", Path: "team/app"}
	err := host.Post(t.Context(), orchestration.ReviewStatus{
		Kind: githost.GitLab, Request: githost.Request{Repo: repo, Number: 7},
		Head: "deadbeef", State: githost.StatusSuccess, Description: "looks good", TaskID: "tsk_9",
	})
	require.NoError(t, err)
	assert.Contains(t, gotPath, "/statuses/deadbeef")
	wantJSON := `{"state":"success","name":"review","description":"looks good",` +
		`"target_url":"https://hyp.example/team?task=tsk_9"}`
	assert.JSONEq(t, wantJSON, gotBody)
}
