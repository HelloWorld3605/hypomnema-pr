package githubapp

import (
	"context"
	"errors"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// mergedCIEnded acts on a check suite or workflow run that completed on a commit of a branch (issue #1780): when an
// open Run waits for the CI on that branch after its Task's pull request merged there, and the commit is that merge
// commit or a later one that contains it, it reads the commit's CI, as ciEnded reads a pull request's after an event
// on it (t3code reads the pull request again on each of its events, gitHubPullRequestEvents.ts:15-21). Once every
// check and workflow run of the commit has ended, the Run is told once (orchestration.WakeMergedCI). A commit whose
// CI was only canceled, with nothing failed, tells nothing: a concurrency group cancels the run a newer commit
// superseded, whose own CI is then waited for, as OpenClaw's waiter ignores canceled runs (skills/github/
// SKILL.md:171). A commit with no check and no workflow run tells nothing either. Nothing is read of GitHub while
// no Run waits on the repository.
func (a *App) mergedCIEnded(ctx context.Context, ev Event, suite *Suite) error {
	repo, sha, branch := ev.Repo(), strings.ToLower(suite.HeadSHA), suite.HeadBranch
	if repo == "" || sha == "" || branch == "" {
		return nil
	}

	at := githost.Repo{Host: githost.GitHubHost, Path: repo}

	all, err := a.svc.MergedCIWaits(ctx, at)
	if err != nil {
		return err
	}

	var waits []orchestration.MergedCIWait

	for _, w := range all {
		if w.Base == branch {
			waits = append(waits, w)
		}
	}

	if len(waits) == 0 {
		return nil
	}

	token, ok, err := a.TokenFor(ctx, Host, repo)
	if err != nil || !ok {
		return err
	}

	// Whether the commit contains each merge commit, asked once a merge commit.
	contains := map[string]bool{}

	var (
		waiting []orchestration.MergedCIWait
		errs    []error
	)

	for _, w := range waits {
		in, asked := contains[w.MergeCommit]
		if !asked {
			in, err = githost.CommitContains(ctx, a.client.HTTP, at, w.MergeCommit, sha, token.Value)
			if err != nil {
				// What GitHub answers may repeat the token: it never reaches a log.
				errs = append(errs, errors.New(strings.ReplaceAll(err.Error(), token.Value, "[token]")))

				continue
			}

			contains[w.MergeCommit] = in
		}

		if in {
			waiting = append(waiting, w)
		}
	}

	if len(waiting) == 0 {
		return errors.Join(errs...)
	}

	ci, err := githost.ReadCommit(ctx, a.client.HTTP, at, sha, token.Value)
	if err != nil {
		return errors.Join(append(errs, errors.New(strings.ReplaceAll(err.Error(), token.Value, "[token]")))...)
	}

	superseded := len(ci.Failing) == 0 && len(ci.Canceled) > 0
	if len(ci.Pending) > 0 || superseded || (ci.Checks == 0 && len(ci.Runs) == 0) {
		return errors.Join(errs...)
	}

	ended := orchestration.MergedCI{
		Commit: sha, Conclusion: orchestration.MergedCIPassed, Failing: ci.Failing, Runs: ci.Runs,
	}
	if len(ci.Failing) > 0 {
		ended.Conclusion = orchestration.MergedCIFailed
	}

	for _, w := range waiting {
		if _, err := a.svc.WakeMergedCI(ctx, w, ended); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
