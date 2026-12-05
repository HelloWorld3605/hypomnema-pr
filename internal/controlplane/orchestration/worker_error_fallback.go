package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// ChainHandoffWorkerError is the reason recorded on the event of the Dispatch a Task runs next on another entry of its
// chain (issue #1997), with the entries it moved from and to; the rate-limit hand-off of issue #1827 is recorded by
// the Dispatch's fallback_for.
const ChainHandoffWorkerError = "worker_error"

// workerErrorFallbacksUsed counts the Dispatches of the Task before d that ended worker_error: each one moved the Task
// to its next entry, or counted as a failure when none was left.
func workerErrorFallbacksUsed(ctx context.Context, q *store.Queries, d store.Dispatch) (int, error) {
	used := 0
	for cur := d; ; {
		prev, err := q.PreviousDispatchOfTask(ctx, cur.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return used, nil
		}
		if err != nil {
			return 0, fmt.Errorf("reading the previous dispatch of %s: %w", cur.ID, err)
		}
		if FailureClass(prev.FailureClass.String) == FailureWorkerError {
			used++
		}
		cur = prev
	}
}

// resolveWorkerErrorFallback resolves the next entry of the chain for a Task whose Dispatch ended worker_error (issue
// #1997): the process ended without finish, or the model's run failed. From oh-my-opencode's runtime_fallback
// (docs/reference/configuration.md:1130-1166): the next backup model, at most WorkerErrorFallbacks times. ok is false
// when the Task is pinned, its Dispatch resumed from a Gate, its entry is no longer in the routing or it has no entry
// after its own; exhausted when the Task used its fallbacks, whether or not an entry was left, which fails the Task.
func resolveWorkerErrorFallback(ctx context.Context, q *store.Queries, task store.Task, last store.Dispatch,
	stored, current []profilestore.RoleEntry, version store.ProfileVersion, at int, open bool,
) (r resolved, ok, exhausted bool, err error) {
	// A Dispatch that resumed from an answered Gate carries the owner's answer, which the next entry would not get.
	if task.Runtime.Valid || task.Model.Valid || last.ResumeFailed == 1 || last.RoleChain == "" || at < 0 ||
		last.GateQuestionID.Valid {
		return resolved{}, false, false, nil
	}
	// A Dispatch that already started a tool call cannot move to another model: replaying the Task on a fallback
	// model could repeat those tool side-effects (From: OpenClaw f8d65cf0a, src/agents/cli-runner/execute.ts:631-637).
	hasTools, err := q.DispatchHasToolCalls(ctx, last.ID)
	if err != nil {
		return resolved{}, false, false, fmt.Errorf("checking tool calls of dispatch %s: %w", last.ID, err)
	}
	if hasTools != 0 {
		return resolved{}, false, false, nil
	}
	used, err := workerErrorFallbacksUsed(ctx, q, last)
	if err != nil {
		return resolved{}, false, false, err
	}
	if used >= WorkerErrorFallbacks {
		return resolved{}, false, true, nil
	}
	r, ok, err = resolveNextEntry(ctx, q, task, stored, current, version, at, open,
		func(profilestore.RoleEntry) bool { return false })
	if err != nil || !ok {
		return resolved{}, false, false, err
	}
	r.handoffFrom, r.handoffReason = entryName(stored[last.ChainEntry.Int64-1]), ChainHandoffWorkerError
	return r, true, false, nil
}

// workerErrorFallbackAtSettle says, for a Dispatch that just ended worker_error, whether the Task goes on to the next
// entry of its chain, or has used its fallbacks and fails.
func workerErrorFallbackAtSettle(ctx context.Context, q *store.Queries, d store.Dispatch,
) (ok, exhausted bool, err error) {
	if d.RoleChain == "" {
		return false, false, nil
	}
	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return false, false, notFound(err, "task", d.TaskID)
	}
	stored, err := dispatchRoleChain(d)
	if err != nil {
		return false, false, err
	}
	version, err := q.GetProfileVersion(ctx, d.ProfileVersionID.String)
	if err != nil {
		return false, false, notFound(err, "profile version", d.ProfileVersionID.String)
	}
	current, currentVersion, err := currentChain(ctx, q, task, version)
	switch {
	case errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) || errors.Is(err, profilestore.ErrRoleEntry):
		return false, false, nil
	case err != nil:
		return false, false, err
	}
	at := entryIndex(current, stored[d.ChainEntry.Int64-1])
	_, ok, exhausted, err = resolveWorkerErrorFallback(ctx, q, task, d, stored, current, currentVersion, at, false)
	return ok, exhausted, err
}

// entryCooling is a chain entry of a role and kind, as the cooldown of a failed one is kept.
type entryCooling struct {
	role, kind string
	entry      profilestore.RoleEntry
}

// loadFailedEntries reads the entries whose Dispatch ended worker_error within WorkerErrorEntryCooldown, mapped to
// when each is skipped until (issue #1997; oh-my-opencode runtime_fallback cooldown_seconds: 60).
func loadFailedEntries(ctx context.Context, q *store.Queries, now int64) (map[entryCooling]int64, error) {
	since := sql.NullInt64{Int64: now - WorkerErrorEntryCooldown.Milliseconds(), Valid: true}
	rows, err := q.ListRecentWorkerErrorEntries(ctx, since)
	if err != nil {
		return nil, fmt.Errorf("listing the entries that failed lately: %w", err)
	}
	out := map[entryCooling]int64{}
	for _, row := range rows {
		d := store.Dispatch{ID: "", RoleChain: row.RoleChain, ChainEntry: row.ChainEntry}
		entry, ok := dispatchRoleEntry(d)
		if !ok {
			continue
		}
		key := entryCooling{role: row.Profile, kind: row.Kind, entry: entry}
		out[key] = max(out[key], row.SettledAt+WorkerErrorEntryCooldown.Milliseconds())
	}
	return out, nil
}

// failedEntryUntil is until when the chain entry r runs is skipped for the Task's role and kind, 0 when it is not.
func (p *placement) failedEntryUntil(r resolved) int64 {
	if len(r.chain) == 0 || r.chainIndex >= len(r.chain) {
		return 0
	}
	until := p.failed[entryCooling{role: r.role, kind: r.kind, entry: r.chain[r.chainIndex]}]
	if until <= p.now {
		return 0
	}
	return until
}
