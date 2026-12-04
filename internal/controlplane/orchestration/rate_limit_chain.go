package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// entryRateLimitExhausted reports whether the chain entry that last ran on has
// exhausted its consecutive rate_limited retry budget (issue #1827): either
// RateLimitEntryRetries consecutive rate_limited Dispatches on that entry, a
// reset that moved strictly later than the previous attempt's reset on that
// entry, or an accumulated wait across consecutive rate_limited attempts on
// that entry of at least RateLimitEntryMaxWait. A single rate_limited Dispatch
// is never exhausted, so a normal short rate limit still waits and retries on
// the same entry.
func entryRateLimitExhausted(
	ctx context.Context, q *store.Queries, last store.Dispatch, entry profilestore.RoleEntry,
) (bool, error) {
	if DispatchStatus(last.Status) != DispatchFailed || FailureClass(last.FailureClass.String) != FailureRateLimited {
		return false, nil
	}
	streak := []store.Dispatch{last}
	cur := last
	for len(streak) < RateLimitEntryRetries {
		prev, err := q.PreviousDispatchOfTask(ctx, cur.ID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return false, fmt.Errorf("reading previous dispatch of %s: %w", cur.ID, err)
		}
		if DispatchStatus(prev.Status) != DispatchFailed || FailureClass(prev.FailureClass.String) != FailureRateLimited {
			break
		}
		prevEntry, ok := dispatchRoleEntry(prev)
		if !ok || prevEntry != entry {
			break
		}
		streak = append(streak, prev)
		cur = prev
	}
	return rateLimitStreakExhausted(streak), nil
}

// exhaustedRateLimitEntries returns the chain entries that exhausted their
// rate_limited retry budget during the Task's current uninterrupted trailing
// sequence of rate_limited Dispatches, mapped to each entry's latest
// settled_at (issue #1827). placeEarlierEntry uses this so a Task that already
// advanced past a moving-reset entry does not bounce back to it unless a new
// account was freed since (#1424).
func exhaustedRateLimitEntries(
	ctx context.Context, q *store.Queries, last store.Dispatch, chainLen int,
) (map[profilestore.RoleEntry]int64, error) {
	out := map[profilestore.RoleEntry]int64{}
	if DispatchStatus(last.Status) != DispatchFailed || FailureClass(last.FailureClass.String) != FailureRateLimited {
		return out, nil
	}
	limit := max(chainLen*RateLimitEntryRetries*4, 32)
	byEntry := map[profilestore.RoleEntry][]store.Dispatch{}
	cur := last
	for range limit {
		if DispatchStatus(cur.Status) != DispatchFailed || FailureClass(cur.FailureClass.String) != FailureRateLimited {
			break
		}
		if entry, ok := dispatchRoleEntry(cur); ok {
			byEntry[entry] = append(byEntry[entry], cur)
		}
		prev, err := q.PreviousDispatchOfTask(ctx, cur.ID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading previous dispatch of %s: %w", cur.ID, err)
		}
		cur = prev
	}
	for entry, streak := range byEntry {
		if rateLimitStreakExhausted(streak) {
			// streak is newest-first, so streak[0] holds the latest settled_at.
			out[entry] = streak[0].SettledAt.Int64
		}
	}
	return out, nil
}

// rateLimitStreakExhausted reports whether a newest-first slice of consecutive
// rate_limited Dispatches on the same chain entry has exhausted the entry's
// retry budget.
func rateLimitStreakExhausted(streak []store.Dispatch) bool {
	if len(streak) < 2 {
		return false
	}
	if len(streak) >= RateLimitEntryRetries {
		return true
	}
	// Moving reset: a newer attempt's reset moved strictly later than an older
	// attempt's reset on the same entry.
	for i := range len(streak) - 1 {
		newer, older := streak[i], streak[i+1]
		if newer.ResetsAt.Valid && older.ResetsAt.Valid && newer.ResetsAt.Int64 > older.ResetsAt.Int64 {
			return true
		}
	}
	// Accumulated wait across the streak reaches RateLimitEntryMaxWait.
	var waited int64
	for _, d := range streak {
		if d.ResetsAt.Valid && d.SettledAt.Valid && d.ResetsAt.Int64 > d.SettledAt.Int64 {
			waited += d.ResetsAt.Int64 - d.SettledAt.Int64
		}
	}
	return waited >= RateLimitEntryMaxWait.Milliseconds()
}

func dispatchRoleEntry(d store.Dispatch) (profilestore.RoleEntry, bool) {
	if d.RoleChain == "" {
		return profilestore.RoleEntry{}, false
	}
	chain, err := dispatchRoleChain(d)
	if err != nil {
		return profilestore.RoleEntry{}, false
	}
	return chain[d.ChainEntry.Int64-1], true
}
