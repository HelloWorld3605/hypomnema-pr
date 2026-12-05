package pullrequests

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// FollowEvery is how often the pull requests found on the branches of succeeded Tasks are read:
// pstack's watch-pr polls every 60 s by default (skills/poteto-mode/scripts/watch-pr/cli.ts:110) (issue #1053).
// A branch without one yet is looked up every orchestration.LookUpEvery for a short window (issue #1168).
const FollowEvery = time.Minute

// RequestTimeout bounds one read or status post of a pull request, as identityTimeout bounds a read of a token's
// account.
const RequestTimeout = 10 * time.Second

// App is the optional GitHub App used for repositories it covers (githubapp.App).
type App interface {
	FindRequest(ctx context.Context, kind githost.Kind, repo githost.Repo, branch string, hint *githost.Request,
	) (githost.Request, githost.RequestState, bool, error)
	ReadMergedCI(ctx context.Context) error
}

// RepoClient returns the HTTP client and token to reach repo's host with: its Connection's token and route. A
// repository without a token returns orchestration.ErrCannotFollow.
type RepoClient func(ctx context.Context, repo githost.Repo) (*http.Client, string, error)

// Follower follows pull requests on the branches of succeeded Tasks, finishes settled Runs, and posts queued review
// statuses (issues #1053, #1168, #1279, #1802).
type Follower struct {
	svc        *orchestration.Service
	app        App
	repoClient RepoClient
	publicURL  string
	logger     *slog.Logger
}

// New returns a Follower wired to svc, the optional GitHub App, the repository client factory, the control plane's
// public URL, and logger.
func New(
	svc *orchestration.Service, app App, repoClient RepoClient, publicURL string, logger *slog.Logger,
) *Follower {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Follower{
		svc:        svc,
		app:        app,
		repoClient: repoClient,
		publicURL:  publicURL,
		logger:     logger,
	}
}

// Follow follows, until ctx ends, the pull requests on the branches of succeeded Tasks
// (orchestration.FollowPullRequests): every lookUp the branches without one found yet are looked up, and every
// every interval all are read. A conflict or a failed required check with auto-merge armed is sent to the author as a
// follow-up, and a merge or a close wakes the coordinator (issues #1053, #1168). Every interval, after the reads, the
// queued review statuses are posted (orchestration.PostReviewStatuses, issue #1279), each linking its Task under
// publicURL.
func (f *Follower) Follow(ctx context.Context, lookUp, every time.Duration) {
	statuses := f.ReviewStatusHost()

	looking := time.NewTicker(lookUp)
	defer looking.Stop()

	tick := time.NewTicker(every)
	defer tick.Stop()

	// Once at startup, for the Runs left open while the control plane was down (issue #1802), then every minute.
	f.finishSettledRuns(ctx)

	for {
		found := false

		select {
		case <-ctx.Done():
			return
		case <-looking.C:
		case <-tick.C:
			found = true
		}

		if err := f.svc.FollowPullRequests(ctx, f.ReadPullRequest, found); err != nil && ctx.Err() == nil {
			f.logger.WarnContext(ctx, "following the pull requests of succeeded tasks",
				slog.String("event", "controlplane.pull_requests_failed"), slog.String("error", err.Error()))
		}

		// A merge this pass recorded may have had its CI on the base end already (issue #1780).
		if f.app != nil {
			if err := f.app.ReadMergedCI(ctx); err != nil && ctx.Err() == nil {
				f.logger.WarnContext(ctx, "reading the CI after merges",
					slog.String("event", "controlplane.merged_ci_failed"), slog.String("error", err.Error()))
			}
		}

		if !found {
			continue
		}

		f.finishSettledRuns(ctx)

		if err := f.svc.PostReviewStatuses(ctx, statuses); err != nil && ctx.Err() == nil {
			f.logger.WarnContext(ctx, "posting the review statuses of pull requests",
				slog.String("event", "controlplane.review_statuses_failed"), slog.String("error", err.Error()))
		}
	}
}

// finishSettledRuns finishes the open Runs whose Tasks and pull requests have ended (issue #1802).
func (f *Follower) finishSettledRuns(ctx context.Context) {
	done, err := f.svc.FinishSettledRuns(ctx)
	if err != nil && ctx.Err() == nil {
		f.logger.WarnContext(ctx, "finishing the runs that have ended",
			slog.String("event", "controlplane.finish_runs_failed"), slog.String("error", err.Error()))
	}

	for _, id := range done {
		f.logger.InfoContext(ctx, "finished a run whose tasks and pull requests have ended",
			slog.String("event", "controlplane.run_finished_by_itself"), slog.String("run", id))
	}
}

// ReadPullRequest finds and reads a followed pull request with the token of its repository's Connection, the one
// its worker was given, by the Connection's route, as the account of a token is read (gitIdentities.lookup). A
// repository without a token is not read: orchestration.ErrCannotFollow, as its worker used the node's own login
// and was told to wait for the checks itself (node/runner's prompt).
func (f *Follower) ReadPullRequest(ctx context.Context, req orchestration.FollowedRequest,
) (githost.Request, githost.RequestState, error) {
	// A repository the owner's GitHub App covers is read with the App's token, which counts against the App's own
	// limit (issue #1262).
	var appErr error
	if f.app != nil {
		r, st, ok, err := f.app.FindRequest(ctx, req.Kind, req.Repo, req.Branch, req.Hint)
		if ok {
			return r, st, err
		}

		appErr = err
	}

	client, token, err := f.repoClient(ctx, req.Repo)
	if errors.Is(err, orchestration.ErrCannotFollow) && appErr != nil {
		// The App covers the repository but its token could not be made: a failure that says nothing of the pull
		// request, not a repository without a token (issue #2101).
		return githost.Request{}, githost.RequestState{}, appErr
	}

	if err != nil {
		return githost.Request{}, githost.RequestState{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()

	r, st, err := githost.FindRequest(ctx, client, req.Kind, req.Repo, req.Branch, req.Hint, token)
	if errors.Is(err, githost.ErrNoRequest) {
		return githost.Request{}, githost.RequestState{}, err
	}

	if err != nil {
		return githost.Request{}, githost.RequestState{}, hideToken(err, token)
	}

	// Only the GitHub App's deliveries say when the CI on the base ends after a merge (issue #1780): a repository it
	// does not cover keeps no merge commit, so its coordinator is not told to wait for a wake-up that never comes.
	st.Base, st.MergeCommit = "", ""

	return r, st, nil
}

// ReviewStatusHost reads pull requests and posts the review status with the token of each repository's
// Connection (issue #1279); a branch's pull request is found as ReadPullRequest finds it, with the GitHub App's
// token where the App covers the repository. The App asks only to read statuses (githubapp.Permissions), so the
// status is posted with the Connection's token; a repository without one gets none. A status links its Task on
// the control plane's Team page when publicURL is set.
func (f *Follower) ReviewStatusHost() orchestration.ReviewStatusHost {
	return orchestration.ReviewStatusHost{
		Find: f.ReadPullRequest,
		Read: func(ctx context.Context, kind githost.Kind, r githost.Request) (githost.RequestState, error) {
			client, token, err := f.repoClient(ctx, r.Repo)
			if err != nil {
				return githost.RequestState{}, err
			}

			ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
			defer cancel()

			st, err := githost.ReadRequest(ctx, client, kind, r, token)

			return st, hideToken(err, token)
		},
		Post: func(ctx context.Context, s orchestration.ReviewStatus) error {
			client, token, err := f.repoClient(ctx, s.Request.Repo)
			if err != nil {
				return err
			}

			target := ""
			if f.publicURL != "" && s.TaskID != "" {
				target = f.publicURL + "/team?" + url.Values{"task": {s.TaskID}}.Encode()
			}

			ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
			defer cancel()

			statusContext := githost.ReviewStatusContext
			if s.Kind == githost.GitLab {
				statusContext = "review"
			}

			return hideToken(githost.PostStatus(ctx, client, s.Kind, s.Request.Repo, s.Head, githost.Status{
				Context: statusContext, State: s.State, Description: s.Description,
				TargetURL: target,
			}, token), token)
		},
	}
}

// hideToken keeps the token out of an error: what a host or a proxy answers may repeat it, and errors reach the log.
func hideToken(err error, token string) error {
	if err == nil || token == "" || !strings.Contains(err.Error(), token) {
		return err
	}

	return errors.New(strings.ReplaceAll(err.Error(), token, "[token]"))
}
