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
// on it (t3code reads the pull request again on each of its events, gitHubPullRequestEvents.ts:15-21), and tells the
// Run once that CI ended (mergedCIOf, orchestration.WakeMergedCI). Nothing is read of GitHub while no Run waits on
// the repository.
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
				errs = append(errs, hideToken(err, token.Value))

				continue
			}

			contains[w.MergeCommit] = in
		}

		if in {
			waiting = append(waiting, w)
		}
	}

	if len(waiting) > 0 {
		errs = append(errs, a.tellMergedCI(ctx, at, sha, token.Value, waiting))
	}

	return errors.Join(errs...)
}

// mergeRecorded reads, once, the CI of the commit a pull request's merge made, right after the merge was recorded
// (review round 1 of PR #1783): GitHub does not keep the order of its deliveries ("Webhook deliveries are out of
// order", docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/troubleshooting-webhooks), so that CI may
// have ended, and its deliveries come and gone, before the one that said the pull request merged. When it has ended,
// the Runs that wait on it are told as a completion would tell them; the transaction that tells them tells each once.
func (a *App) mergeRecorded(ctx context.Context, repo, mergeCommit string) error {
	mergeCommit = strings.ToLower(mergeCommit)
	at := githost.Repo{Host: githost.GitHubHost, Path: repo}

	all, err := a.svc.MergedCIWaits(ctx, at)
	if err != nil {
		return err
	}

	var waits []orchestration.MergedCIWait

	for _, w := range all {
		if w.MergeCommit == mergeCommit {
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

	err = a.tellMergedCI(ctx, at, mergeCommit, token.Value, waits)
	if err == nil {
		a.noteMergeRead(mergedReadKey(repo, mergeCommit))
	}

	return err
}

// ReadMergedCI reads once the CI of each merge commit an open Run waits on that was not read since the control plane
// started, for a merge the minute's pass of the followed pull requests recorded rather than an event of the App's
// (mergeRecorded). A repository the App does not cover is left. What is no longer waited on is forgotten.
func (a *App) ReadMergedCI(ctx context.Context) error {
	if a == nil {
		return nil
	}

	all, err := a.svc.OpenMergedCIWaits(ctx)
	if err != nil {
		return err
	}

	groups := map[string][]orchestration.MergedCIWait{}

	var keys []string

	for _, w := range all {
		repo, ok := RepositoryName(w.Repo.Path)
		if !ok || !strings.EqualFold(w.Repo.Host, Host) {
			continue
		}

		k := mergedReadKey(repo, w.MergeCommit)
		if groups[k] == nil {
			keys = append(keys, k)
		}

		groups[k] = append(groups[k], w)
	}

	a.keepMergeReads(groups)

	var errs []error

	for _, k := range keys {
		if a.mergeRead(k) {
			continue
		}

		waits := groups[k]
		repo, _ := RepositoryName(waits[0].Repo.Path)

		token, ok, err := a.TokenFor(ctx, Host, repo)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if !ok {
			a.noteMergeRead(k)

			continue
		}

		readCtx, cancel := context.WithTimeout(ctx, gitHubRead)
		err = a.tellMergedCI(readCtx, githost.Repo{Host: githost.GitHubHost, Path: repo}, waits[0].MergeCommit,
			token.Value, waits)

		cancel()

		if err != nil {
			errs = append(errs, err)

			continue
		}

		a.noteMergeRead(k)
	}

	return errors.Join(errs...)
}

// tellMergedCI reads the CI of commit sha of repo once and, when it has ended (mergedCIOf), tells each of waits.
func (a *App) tellMergedCI(ctx context.Context, repo githost.Repo, sha, token string,
	waits []orchestration.MergedCIWait,
) error {
	ci, err := githost.ReadCommit(ctx, a.client.HTTP, repo, sha, token)
	if err != nil {
		return hideToken(err, token)
	}

	ended, ok := mergedCIOf(sha, ci)
	if !ok {
		return nil
	}

	var errs []error

	for _, w := range waits {
		if _, err := a.svc.WakeMergedCI(ctx, w, ended); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// mergedCIOf is what a commit's CI tells a Run that waits on it, and false while it tells nothing: while a check or a
// workflow run still goes, and when every check was canceled, as a concurrency group cancels the run a newer commit
// superseded, whose own CI is then waited for, or when there is none. A canceled check does not hide another that
// passed or failed: it is named beside them (review round 1 of PR #1783), as OpenClaw's waiter lets canceled runs pass
// once a green one exists and fails on a failed one (skills/github/SKILL.md:139-171).
func mergedCIOf(sha string, ci githost.CommitCI) (orchestration.MergedCI, bool) {
	ended := orchestration.MergedCI{Commit: sha, Failing: ci.Failing, Canceled: ci.Canceled, Runs: ci.Runs}

	switch {
	case len(ci.Pending) > 0:
		return orchestration.MergedCI{}, false
	case len(ci.Failing) > 0:
		ended.Conclusion = orchestration.MergedCIFailed
	case len(ci.Passed) > 0:
		ended.Conclusion = orchestration.MergedCIPassed
	default:
		return orchestration.MergedCI{}, false
	}

	return ended, true
}

func mergedReadKey(repo, mergeCommit string) string {
	return strings.ToLower(repo) + "@" + strings.ToLower(mergeCommit)
}

// mergeRead says the CI of a merge commit was read once since the control plane started.
func (a *App) mergeRead(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.mergeReads[key]
}

func (a *App) noteMergeRead(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.mergeReads[key] = true
}

// keepMergeReads forgets the merge commits no Run waits on any more.
func (a *App) keepMergeReads(waited map[string][]orchestration.MergedCIWait) {
	a.mu.Lock()
	defer a.mu.Unlock()

	for k := range a.mergeReads {
		if waited[k] == nil {
			delete(a.mergeReads, k)
		}
	}
}

// hideToken keeps the token out of an error: what GitHub answers may repeat it, and errors reach the log.
func hideToken(err error, token string) error {
	if err == nil || token == "" || !strings.Contains(err.Error(), token) {
		return err
	}

	return errors.New(strings.ReplaceAll(err.Error(), token, "[token]"))
}
