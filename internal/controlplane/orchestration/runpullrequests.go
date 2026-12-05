package orchestration

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Reading every pull request found for an open Run (issue #2101). A Run finishes once a pull_request escalation
// says merged or closed for each pull request found for any Dispatch of its Tasks (requestsEnded), but the followed
// pass reads only the last Dispatch of a succeeded Task, and the ended pass only Tasks that failed or were canceled:
// a pull request found by an earlier Dispatch (a fix round, a continuation, a last Dispatch that found another one)
// was never read, and its Run stayed open after it merged. So, as Linear moves an issue to Done when its pull
// request merges (linear.app/docs/github) and Orca's cleanup reads its holds every pass
// (src/main/bots/bot-items-cleanup-holds-read.ts), each minute's pass also reads the pull requests that their Run
// has not seen merged or closed, whichever Dispatch found them, and settles a merged or closed one with the
// escalation the ended pass writes (settleEndedTaskPullRequest): it wakes the coordinator, holds the Run for the CI on
// its base (MergedCIWaits), and sends no follow-up to a worker.
//
// The reads are bounded and backed off as Coder's gitsync worker reads its chats' pull requests, read at 9023596af7:
// at most a batch a tick, the stalest first (defaultBatchSize = 50, AcquireStaleChatDiffStatuses;
// coderd/x/gitsync/worker.go:22,188), an open one read again after a TTL (DiffStatusTTL = 2 min, gitsync.go:25),
// and one that failed backed off (NoTokenBackoff = 10 min, worker.go:36,235). Coder retries for ever; here a pull
// request that cannot be read for lookupUnreadableAfter tries in a row stops holding its Run (inference: else one
// unreadable URL, such as a repository without a token or a deleted one, holds a Run for ever), and the Run's finish
// names it.
const (
	// lookupReadsPerPass bounds the pull requests one pass reads this way (Coder's defaultBatchSize): with
	// lookupReadAgain, at most 1,500 reads an hour, well within GitHub's 5,000 an hour for an App's installation.
	lookupReadsPerPass = 50
	// lookupReadAgain is how long an open pull request is left before it is read again (Coder's DiffStatusTTL).
	lookupReadAgain = 2 * time.Minute
	// lookupRetryAfter is how long a pull request whose read failed is left before it is tried again (Coder's
	// NoTokenBackoff).
	lookupRetryAfter = 10 * time.Minute
	// lookupUnreadableAfter is how many failed reads in a row mark a pull request unreadable: with lookupRetryAfter,
	// at least 110 minutes of failures, longer than an outage of the host usually lasts.
	lookupUnreadableAfter = 12
)

// lookupRead is what one read of a pull request answered in a pass.
type lookupRead struct {
	req githost.Request
	st  githost.RequestState
	err error
}

// errReadBefore marks a failed read of a pull request that an earlier part of the pass made and said already: the
// part that asks again skips it without saying it twice.
var errReadBefore = errors.New("read before in this pass")

// rememberReads wraps read so that what it answers about a pull request is kept in reads, by its URL without case:
// the pass then reads one pull request once, whichever of its parts asks, whether the read succeeded or failed
// (issues #2101, #2128). A branch that has no open pull request says nothing of the one read first (FindRequest's
// hint). A read of the exact pull request (a hint and no branch, as the review stall's and the ended Tasks' parts
// ask) answers what an earlier read in the pass already got without asking the host again; a failed earlier read is
// marked errReadBefore. Each part that settles from a cached read guards it with what the store said before the pass
// read anything (issue #1843).
func rememberReads(read ReadPullRequest, reads map[string]lookupRead) ReadPullRequest {
	return func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		if f.Hint != nil && f.Branch == "" {
			if got, ok := reads[strings.ToLower(requestURL(f.Kind, *f.Hint))]; ok {
				if got.err != nil {
					return githost.Request{}, githost.RequestState{}, fmt.Errorf("%w: %w", errReadBefore, got.err)
				}

				return got.req, got.st, nil
			}
		}

		r, st, err := read(ctx, f)

		switch {
		case err == nil:
			reads[strings.ToLower(requestURL(f.Kind, r))] = lookupRead{req: r, st: st}
		case f.Hint != nil && ctx.Err() == nil && !errors.Is(err, githost.ErrNoRequest):
			reads[strings.ToLower(requestURL(f.Kind, *f.Hint))] = lookupRead{err: err}
		}

		return r, st, err
	}
}

// unreadable reports whether a failed read shows that the pull request cannot be read: the control plane holds no
// token for its repository, or the host answered that it or its repository does not exist. An answer that says
// nothing of it (a 5xx, a 429, a timeout) is not a try, as Coder's gitsync backs such a row off without giving up
// (worker.go:224-245).
func unreadable(err error) bool {
	return errors.Is(err, ErrCannotFollow) || errors.Is(err, githost.ErrRequestGone)
}

// lookupGroup is one pull request to read: its URL, and for each open Run that waits for it, the newest Dispatch of
// the Run that found it, on which its merge or close is written, with what the store said of it before the pass read
// anything (issue #1843): a pull_request event written meanwhile, such as the App's closed then reopened, makes what
// the pass read stale.
type lookupGroup struct {
	url     string
	runs    []endedTaskPullRequest
	befores []endedPRRead
}

// lookupGroups groups the rows by pull request, in the order of their stalest row, and keeps the first limit.
func lookupGroups(rows []store.ListUnsettledPullRequestLookupsRow, limit int) []lookupGroup {
	var groups []lookupGroup

	at := map[string]int{}
	newest := map[string]int64{}

	for _, row := range rows {
		key := strings.ToLower(row.Url)

		i, ok := at[key]
		if !ok {
			if len(groups) == limit {
				continue
			}

			i = len(groups)
			at[key] = i
			groups = append(groups, lookupGroup{url: row.Url})
		}

		e := endedTaskPullRequest{
			TaskID: row.TaskID, RunID: row.RunID, DispatchID: row.DispatchID, URL: row.Url,
			Host: row.RepoHost.String, Repo: row.Repo.String,
		}
		runKey := key + "\x00" + row.RunID

		j := slices.IndexFunc(groups[i].runs, func(r endedTaskPullRequest) bool { return r.RunID == row.RunID })

		switch {
		case j < 0:
			groups[i].runs = append(groups[i].runs, e)
			newest[runKey] = row.DispatchCreatedAt
		case row.DispatchCreatedAt > newest[runKey]:
			groups[i].runs[j] = e
			newest[runKey] = row.DispatchCreatedAt
		}
	}

	return groups
}

// seedReportPullRequests records pull_request_lookups rows for non-reviewer Dispatches of open Runs whose report
// evidence names a pull request of the Run's repository but that have no lookup URL yet and are not currently in
// follow (issue #2128). That brings report-only pull requests — such as an unfollowed repository without a token, or
// a failed/canceled Task — into the minute's read pass so they are read, settled when merged or closed, or marked
// unreadable after lookupUnreadableAfter tries instead of holding their Run forever.
func (s *Service) seedReportPullRequests(ctx context.Context, now int64, follow []FollowedRequest) error {
	rows, err := s.read().ListUnlookedReportDispatches(ctx)
	if err != nil {
		return fmt.Errorf("listing report-only pull requests of open runs: %w", err)
	}

	if len(rows) == 0 {
		return nil
	}

	following := make(map[string]bool, len(follow))
	for _, f := range follow {
		following[f.DispatchID] = true
	}

	kindOf := registeredKind(ctx, s.read())

	type seeded struct {
		dispatchID string
		url        string
	}

	var toSeed []seeded

	for _, row := range rows {
		if following[row.DispatchID] {
			continue
		}

		result, ok := dispatchResult(store.Dispatch{Result: row.Result})
		if !ok {
			continue
		}

		kind, known := kindOf(row.RepoHost.String)
		if !known {
			continue
		}

		repo := githost.Repo{Host: row.RepoHost.String, Path: row.Repo.String}

		hint := evidenceHint(result, repo, kindOf)
		if hint == nil {
			continue
		}

		u := requestURL(kind, *hint)
		if u == "" {
			continue
		}

		toSeed = append(toSeed, seeded{dispatchID: row.DispatchID, url: u})
	}

	if len(toSeed) == 0 {
		return nil
	}

	if err := s.write(ctx, func(q *store.Queries, _ int64) error {
		for _, item := range toSeed {
			if err := q.NotePullRequestLookup(ctx, store.NotePullRequestLookupParams{
				DispatchID: item.dispatchID, Url: item.url, Now: now,
			}); err != nil {
				return fmt.Errorf("recording report-only pull request %s for dispatch %s: %w",
					item.url, item.dispatchID, err)
			}
		}

		return nil
	}); err != nil {
		return err
	}

	return nil
}

// runPullRequestsDue lists, before the pass reads anything, up to lookupReadsPerPass of the pull requests found for
// the Dispatches of open Runs that their Run has not seen merged or closed and that are due at now, with what the
// store says of each.
func (s *Service) runPullRequestsDue(ctx context.Context, now int64) ([]lookupGroup, error) {
	rows, err := s.read().ListUnsettledPullRequestLookups(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("listing the pull requests of open runs to read: %w", err)
	}

	groups := lookupGroups(rows, lookupReadsPerPass)

	for g := range groups {
		groups[g].befores = make([]endedPRRead, len(groups[g].runs))

		changes, err := s.read().PullRequestStateChanges(ctx, groups[g].url)
		if err != nil {
			return nil, fmt.Errorf("reading what the App said of pull request %s: %w", groups[g].url, err)
		}

		for i, row := range groups[g].runs {
			latest, err := s.read().PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
				RunID: nullString(row.RunID), Url: row.URL,
			})
			if err != nil {
				return nil, fmt.Errorf("reading what run %s's pull request %s did: %w", row.RunID, row.URL, err)
			}

			states, err := s.read().PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
				TaskID: nullString(row.TaskID), DispatchID: nullString(row.DispatchID),
			})
			if err != nil {
				return nil, fmt.Errorf("reading what task %s's pull request did: %w", row.TaskID, err)
			}

			groups[g].befores[i] = endedPRRead{
				checked: true, latestState: latest, eventCount: len(states), changesChecked: true, stateChanges: changes,
			}
		}
	}

	return groups, nil
}

// readRunPullRequests reads the pull requests due (runPullRequestsDue, listed at now before the pass read anything)
// and settles each one that merged or closed. What this pass read already, in reads, is not read again, and any read
// of a pull request that succeeded in it starts its tries over. A read that shows the pull request cannot be read is
// a try, kept on the lookups; another failure only backs it off. The errors returned are the store's and the reads'
// this part made, other than unreadable ones, joined.
func (s *Service) readRunPullRequests(ctx context.Context, read ReadPullRequest, reads map[string]lookupRead,
	due []lookupGroup, now int64,
) error {
	var errs []error

	var readElsewhere []string

	for url, got := range reads {
		if got.err == nil {
			readElsewhere = append(readElsewhere, url)
		}
	}

	if len(readElsewhere) > 0 {
		errs = append(errs, s.write(ctx, func(q *store.Queries, _ int64) error {
			for _, url := range readElsewhere {
				if err := q.ResetPullRequestReadTries(ctx, url); err != nil {
					return fmt.Errorf("starting the tries of pull request %s over: %w", url, err)
				}
			}

			return nil
		}))
	}

	kindOf := registeredKind(ctx, s.read())

	for _, g := range due {
		if ctx.Err() != nil {
			break
		}

		errs = append(errs, s.readRunPullRequest(ctx, read, reads, kindOf, now, g))
	}

	return errors.Join(errs...)
}

func (s *Service) readRunPullRequest(ctx context.Context, read ReadPullRequest, reads map[string]lookupRead,
	kindOf func(string) (githost.Kind, bool), now int64, g lookupGroup,
) error {
	first := g.runs[0]
	repo := githost.Repo{Host: first.Host, Path: first.Repo}

	kind, known := kindOf(first.Host)

	var hint *githost.Request
	if known {
		hint = hintOf(g.url, repo, kindOf)
	}

	if hint == nil {
		// Its host is no longer registered, or the URL is not of the Run's repository: it cannot be read.
		return s.noteRunPullRequestRead(ctx, now, g.url, readCannot)
	}

	got, remembered := reads[strings.ToLower(g.url)]
	if !remembered {
		_, st, err := read(ctx, FollowedRequest{
			TaskID: first.TaskID, RunID: first.RunID, DispatchID: first.DispatchID, Kind: kind, Repo: repo,
			Hint: hint, Found: true, URL: g.url,
		})
		got = lookupRead{st: st, err: err}
		reads[strings.ToLower(g.url)] = got
	}

	if got.err != nil {
		if ctx.Err() != nil {
			return nil //nolint:nilerr // stopping: the read is not a try
		}

		how := readFailedAnswer
		if unreadable(got.err) {
			how = readCannot
		}

		if err := s.noteRunPullRequestRead(ctx, now, g.url, how); err != nil {
			return err
		}

		if remembered || unreadable(got.err) {
			// Said by the part of the pass that read it, or counted as a try.
			return nil
		}

		return fmt.Errorf("reading the pull request %s of an open run: %w", g.url, got.err)
	}

	if err := s.noteRunPullRequestRead(ctx, now, g.url, readOpen); err != nil {
		return err
	}

	var errs []error

	for i, row := range g.runs {
		// What the store said before the pass read anything guards a read made by any part of it: a pull_request
		// event written since, such as the App's closed then reopened, makes the read stale, and it is neither kept
		// on the lookup nor settled (issue #1843). The next read is fresh.
		stale, err := s.pullRequestChangedSince(ctx, row, g.befores[i])
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if stale {
			continue
		}

		if err := s.recordPullRequestState(ctx, row.RunID, row.TaskID, row.DispatchID, row.URL, got.st,
			false); err != nil {
			errs = append(errs, err)

			continue
		}

		if got.st.Status != githost.RequestMerged && got.st.Status != githost.RequestClosed {
			continue
		}

		waiting, err := waitsForOwner(ctx, s.read(), row.RunID)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if waiting {
			continue
		}

		if _, err := s.settleEndedTaskPullRequest(ctx, row, got.st, g.befores[i]); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// pullRequestChangedSince reports whether a pull_request event of row's Run about its URL, or of its Dispatch, was
// written since before was taken, or the App said the pull request merged, closed or reopened since (even with no
// escalation written, as for a Run waiting for its owner), as settleEndedTaskPullRequest checks it (issue #1843).
func (s *Service) pullRequestChangedSince(ctx context.Context, row endedTaskPullRequest, before endedPRRead,
) (bool, error) {
	if !before.checked {
		return false, nil
	}

	latest, err := s.read().PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
		RunID: nullString(row.RunID), Url: row.URL,
	})
	if err != nil {
		return false, fmt.Errorf("reading what run %s's pull request %s did: %w", row.RunID, row.URL, err)
	}

	if latest != before.latestState {
		return true, nil
	}

	states, err := s.read().PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
		TaskID: nullString(row.TaskID), DispatchID: nullString(row.DispatchID),
	})
	if err != nil {
		return false, fmt.Errorf("reading what task %s's pull request did: %w", row.TaskID, err)
	}

	if len(states) != before.eventCount {
		return true, nil
	}

	if !before.changesChecked {
		return false, nil
	}

	changes, err := s.read().PullRequestStateChanges(ctx, row.URL)
	if err != nil {
		return false, fmt.Errorf("reading what the App said of pull request %s: %w", row.URL, err)
	}

	return changes != before.stateChanges, nil
}

// waitsForOwner reports whether the Run waits for the owner's decision on a review stall (maxReviewRounds incorrect
// verdicts): this path then settles none of its pull requests, and leaves them to what the owner decides; once
// the Run's work goes on, the next read settles them (review round 2 of PR #2103). Such a Run stays open whatever
// its pull requests did (reviewHoldsRun).
func waitsForOwner(ctx context.Context, q *store.Queries, runID string) (bool, error) {
	stall, err := activeReviewStall(ctx, q, runID)
	if err != nil {
		return false, err
	}

	return stall != nil && stall.WaitingForOwner, nil
}

// settleFoundClosedPullRequest settles, without reading the host, the pull request at url that the App's merged or
// closed delivery names, on the newest Dispatch of each open Run that found it, has not seen it merged or closed and
// does not wait for the owner (waitsForOwner), with the escalation readRunPullRequests writes. It says how many it settled.
func (s *Service) settleFoundClosedPullRequest(ctx context.Context, url string, st githost.RequestState,
) (int, error) {
	rows, err := s.read().ListUnsettledPullRequestLookups(ctx, math.MaxInt64)
	if err != nil {
		return 0, fmt.Errorf("listing the pull requests of open runs: %w", err)
	}

	rows = slices.DeleteFunc(rows, func(r store.ListUnsettledPullRequestLookupsRow) bool {
		return !strings.EqualFold(r.Url, url)
	})

	var (
		settled int
		errs    []error
	)

	for _, g := range lookupGroups(rows, 1) {
		for _, row := range g.runs {
			waiting, err := waitsForOwner(ctx, s.read(), row.RunID)
			if err != nil {
				errs = append(errs, err)

				continue
			}

			if waiting {
				continue
			}

			written, err := s.settleEndedTaskPullRequest(ctx, row, st, endedPRRead{})
			if err != nil {
				errs = append(errs, err)

				continue
			}

			if written {
				settled++
			}
		}
	}

	return settled, errors.Join(errs...)
}

// readOutcome is how a read of a pull request ended, for noteRunPullRequestRead.
type readOutcome int

const (
	// readOpen: it was read: its tries start over, and it is due again after lookupReadAgain.
	readOpen readOutcome = iota
	// readFailedAnswer: the host failed to answer (a 5xx, a 429, a timeout): no try, due again after lookupReadAgain.
	readFailedAnswer
	// readCannot: it cannot be read: one more try, due again after lookupRetryAfter.
	readCannot
)

// noteRunPullRequestRead keeps, on every lookup that found url, how a read of it ended.
func (s *Service) noteRunPullRequestRead(ctx context.Context, now int64, url string, how readOutcome) error {
	err := s.write(ctx, func(q *store.Queries, _ int64) error {
		switch how {
		case readOpen:
			return q.NotePullRequestRead(ctx, store.NotePullRequestReadParams{
				NextReadAt: now + lookupReadAgain.Milliseconds(), Url: url,
			})
		case readFailedAnswer:
			return q.PostponePullRequestRead(ctx, store.PostponePullRequestReadParams{
				NextReadAt: now + lookupReadAgain.Milliseconds(), Url: url,
			})
		case readCannot:
		}

		return q.NotePullRequestReadFailed(ctx, store.NotePullRequestReadFailedParams{
			NextReadAt: now + lookupRetryAfter.Milliseconds(), Tries: lookupUnreadableAfter, Now: now, Url: url,
		})
	})
	if err != nil {
		return fmt.Errorf("noting a read of pull request %s: %w", url, err)
	}

	return nil
}

// unreadableRequests lists the pull requests of a Run that the control plane could not read and that it has not
// seen merged or closed: they no longer hold the Run, and its finish names them.
func unreadableRequests(ctx context.Context, q *store.Queries, runID string) ([]string, error) {
	urls, err := q.UnreadablePullRequestURLsOfRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("listing the pull requests run %s could not read: %w", runID, err)
	}

	var out []string

	for _, url := range urls {
		state, err := q.PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
			RunID: nullString(runID), Url: url,
		})
		if err != nil {
			return nil, fmt.Errorf("reading what run %s's pull request %s did: %w", runID, url, err)
		}

		if state != string(PullRequestMerged) && state != string(PullRequestClosed) {
			out = append(out, url)
		}
	}

	return out, nil
}
