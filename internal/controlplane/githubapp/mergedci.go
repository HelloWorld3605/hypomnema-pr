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
		_, err := a.tellMergedCI(ctx, at, sha, token.Value, waiting)
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// mergeRecorded reads, once, the CI after a pull request's merge, right after the merge was recorded (review round 1
// of PR #1783): GitHub does not keep the order of its deliveries ("Webhook deliveries are out of order",
// docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/troubleshooting-webhooks), so that CI may have ended,
// and its deliveries come and gone, before the one that said the pull request merged (catchUp).
func (a *App) mergeRecorded(ctx context.Context, repo, mergeCommit string) error {
	mergeCommit = strings.ToLower(mergeCommit)
	at := githost.Repo{Host: githost.GitHubHost, Path: repo}

	all, err := a.svc.MergedCIWaits(ctx, at)
	if err != nil {
		return err
	}

	// Group by base branch so catchUp never mixes waiters on different bases that share a merge commit (issue #1788).
	groups := map[string][]orchestration.MergedCIWait{}

	var bases []string

	for _, w := range all {
		if w.MergeCommit != mergeCommit {
			continue
		}

		if groups[w.Base] == nil {
			bases = append(bases, w.Base)
		}

		groups[w.Base] = append(groups[w.Base], w)
	}

	if len(bases) == 0 {
		return nil
	}

	token, ok, err := a.TokenFor(ctx, Host, repo)
	if err != nil || !ok {
		return err
	}

	var errs []error

	for _, base := range bases {
		waits := groups[base]

		if err := a.catchUp(ctx, at, token.Value, waits); err != nil {
			errs = append(errs, err)

			continue
		}

		a.noteMergeReads(waits)
	}

	return errors.Join(errs...)
}

// ReadMergedCI reads once the CI after each merge an open Run waits on that was not read for its Task since the
// control plane started (catchUp), for a merge the minute's pass of the followed pull requests recorded rather than an
// event of the App's (mergeRecorded). It is kept by the waiting Task, not by the commit: a Task that continues another
// on the same branch and pull request (issue #690) waits on the same merge commit on its own (review round 2 of PR
// #1783). A repository the App does not cover is left. What is no longer waited on is forgotten.
func (a *App) ReadMergedCI(ctx context.Context) error {
	if a == nil {
		return nil
	}

	all, err := a.svc.OpenMergedCIWaits(ctx)
	if err != nil {
		return err
	}

	a.keepMergeReads(all)

	// The waits not read yet, by repository, merge commit, and base branch, each read once (issue #1788).
	type mergeKey struct {
		repo        string
		mergeCommit string
		base        string
	}

	groups := map[mergeKey][]orchestration.MergedCIWait{}

	var keys []mergeKey

	for _, w := range all {
		repo, ok := RepositoryName(w.Repo.Path)
		if !ok || !strings.EqualFold(w.Repo.Host, Host) || a.mergeRead(w) {
			continue
		}

		k := mergeKey{repo: repo, mergeCommit: w.MergeCommit, base: w.Base}
		if groups[k] == nil {
			keys = append(keys, k)
		}

		groups[k] = append(groups[k], w)
	}

	var errs []error

	for _, k := range keys {
		waits := groups[k]
		repo, _ := RepositoryName(waits[0].Repo.Path)

		token, ok, err := a.TokenFor(ctx, Host, repo)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if !ok {
			a.noteMergeReads(waits)

			continue
		}

		readCtx, cancel := context.WithTimeout(ctx, gitHubRead)
		err = a.catchUp(readCtx, githost.Repo{Host: githost.GitHubHost, Path: repo}, token.Value, waits)

		cancel()

		if err != nil {
			errs = append(errs, err)

			continue
		}

		a.noteMergeReads(waits)
	}

	return errors.Join(errs...)
}

// catchUp reads the CI after a merge once for waits, which wait on one merge commit of one branch: the merge commit's
// own, and, when that tells nothing (every check canceled, or none), the branch's head when it contains the merge,
// as a completion on that head would have read it (mergedCIEnded's ancestry step; review round 2 of PR #1783): a
// concurrency group cancels the merge commit's run when the next commit lands, and that commit's completions may have
// come before the merge was recorded. While the merge commit's CI still runs its completion will tell, so the head is
// not read. Whatever tells them, WakeMergedCI tells each Task once.
func (a *App) catchUp(ctx context.Context, repo githost.Repo, token string, waits []orchestration.MergedCIWait) error {
	merge, base := waits[0].MergeCommit, waits[0].Base

	told, err := a.tellMergedCI(ctx, repo, merge, token, waits)
	if err != nil || told != ciSilent {
		return err
	}

	head, err := githost.BranchHead(ctx, a.client.HTTP, repo, base, token)
	if err != nil {
		return hideToken(err, token)
	}

	if head = strings.ToLower(head); head == merge {
		return nil
	}

	in, err := githost.CommitContains(ctx, a.client.HTTP, repo, merge, head, token)
	if err != nil || !in {
		return hideToken(err, token)
	}

	_, err = a.tellMergedCI(ctx, repo, head, token, waits)

	return err
}

// What a read of a commit's CI did for the Runs that wait on it.
type ciTold int

const (
	// ciRunning: a check or a workflow run still goes; its completion will tell.
	ciRunning ciTold = iota
	// ciSilent: it ended telling nothing, every check canceled or none there.
	ciSilent
	// ciEnded: it ended, and the waits were told.
	ciEnded
)

// tellMergedCI reads the CI of commit sha of repo once and, when it has ended (mergedCIOf), tells each of waits.
func (a *App) tellMergedCI(ctx context.Context, repo githost.Repo, sha, token string,
	waits []orchestration.MergedCIWait,
) (ciTold, error) {
	ci, err := githost.ReadCommit(ctx, a.client.HTTP, repo, sha, token)
	if err != nil {
		return ciRunning, hideToken(err, token)
	}

	if len(ci.Pending) > 0 {
		return ciRunning, nil
	}

	ended, ok := mergedCIOf(sha, ci)
	if !ok {
		return ciSilent, nil
	}

	var errs []error

	for _, w := range waits {
		if _, err := a.svc.WakeMergedCI(ctx, w, ended); err != nil {
			errs = append(errs, err)
		}
	}

	return ciEnded, errors.Join(errs...)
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

// mergeReadKey keys the read memory by the waiting Task and its merge commit.
func mergeReadKey(w orchestration.MergedCIWait) string { return w.TaskID + "@" + w.MergeCommit }

// mergeRead says the CI after w's merge was read once for its Task since the control plane started.
func (a *App) mergeRead(w orchestration.MergedCIWait) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.mergeReads[mergeReadKey(w)]
}

func (a *App) noteMergeReads(waits []orchestration.MergedCIWait) {
	a.mu.Lock()
	defer a.mu.Unlock()

	for _, w := range waits {
		a.mergeReads[mergeReadKey(w)] = true
	}
}

// keepMergeReads forgets the waits that ended.
func (a *App) keepMergeReads(waits []orchestration.MergedCIWait) {
	waited := make(map[string]bool, len(waits))
	for _, w := range waits {
		waited[mergeReadKey(w)] = true
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	for k := range a.mergeReads {
		if !waited[k] {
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
