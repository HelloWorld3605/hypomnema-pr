package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/policyrefusal"
)

// gatewayRefusal is the gateway's record of a request of a Dispatch the provider refused for its safety policy
// (issue #1413); found is false when it recorded none.
type gatewayRefusal struct {
	found   bool
	account string
	// text is the usage row's error, the provider's code before its message as the gateway writes it
	// ("cyber_policy: …").
	text string
}

func gatewayRefusalOf(ctx context.Context, q *store.Queries, dispatchID string) (gatewayRefusal, error) {
	rows, err := q.GatewayRefusalOfDispatch(ctx, dispatchID)
	if err != nil {
		return gatewayRefusal{}, fmt.Errorf("reading the refusals of %s: %w", dispatchID, err)
	}

	if len(rows) == 0 {
		return gatewayRefusal{}, nil
	}

	return gatewayRefusal{found: true, account: rows[0].AccountID, text: rows[0].Error}, nil
}

// refusedThroughGateway settles a worker's failure as a refusal when the gateway recorded one for the Dispatch (review
// round 1 of PR #1423). The gateway reads the provider's typed code from the parsed answer, but the Codex CLI prints a
// typed refusal as the provider's message alone (codex-rs/codex-api/src/sse/responses.rs, cyber_policy_error_is_fatal),
// so the node cannot tell it from the worker's failure. Codex ends the turn on such a refusal and never retries it
// (codex-rs/protocol/src/error.rs, RetryPolicy::Never), so a Dispatch that failed after one failed for it.
func refusedThroughGateway(ctx context.Context, q *store.Queries, d store.Dispatch, class FailureClass,
) (FailureClass, error) {
	if class != FailureWorkerError {
		return class, nil
	}

	r, err := gatewayRefusalOf(ctx, q, d.ID)
	if err != nil || !r.found {
		return class, err
	}

	return FailurePolicyRefusal, nil
}

// refusalBlocks handles a Dispatch the provider refused for its safety policy (issues #1413, #1917): when the Task
// runs down a chain and a later entry of a different, unrefused vendor is available (with no approved external write),
// the Task returns to ready so the scheduler hands it off to that vendor (Hermes agent/error_classifier.py:560,569;
// LiteLLM litellm/router.py:93; owner, 2026-12-04). Otherwise it blocks the Task with BlockedPolicyRefusal: nothing
// retries it on the same vendor, the failure is not counted towards the breaker, and its status event tells the owner
// once what Codex shows beside such a refusal (codex-rs/tui/src/chatwidget/turn_runtime.rs, on_cyber_policy_error):
// the provider's own message, and where to ask for access; with them the model and the account, when known.
func refusalBlocks(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, conv store.Conversation,
	result *Result,
) error {
	canFallBack, err := hasRefusalFallback(ctx, q, d)
	if err != nil {
		return err
	}
	if canFallBack {
		return transitionTask(ctx, q, now, d.TaskID, TaskReady, BlockedNone, "")
	}

	_, e, err := moveTask(ctx, q, now, d.TaskID, TaskBlocked, BlockedPolicyRefusal, "")
	if err != nil {
		return err
	}

	var message string
	if result != nil {
		message = result.Summary
	}

	if message != "" {
		e.payload["message"] = message
	}

	if d.Model.Valid && d.Model.String != "" {
		e.payload["model"] = d.Model.String
	}

	r, err := gatewayRefusalOf(ctx, q, d.ID)
	if err != nil {
		return err
	}

	account := conv.AccountRef
	if account == profilestore.GatewayAccountRef {
		account = r.account
	}

	if account != "" {
		e.payload["account"] = account
	}

	if url := policyrefusal.AccessURL(refusalKind(r, message)); url != "" {
		e.payload["access_url"] = url
	}

	return emit(ctx, q, now, e)
}

// refusalKind is which policy refused, for the access page only: the code the gateway's row leads with, else what the
// worker's words say.
func refusalKind(r gatewayRefusal, message string) policyrefusal.Kind {
	if code, _, ok := strings.Cut(r.text, ":"); ok {
		if k := policyrefusal.OfCode(code); k != policyrefusal.None {
			return k
		}
	} else if k := policyrefusal.OfCode(r.text); k != policyrefusal.None {
		return k
	}

	return policyrefusal.OfText(message)
}

// hasRefusalFallback reports whether a Dispatch that just settled with FailurePolicyRefusal has a later
// different-vendor entry in its chain that can take over the Task instead of blocking it (issue #1917).
func hasRefusalFallback(ctx context.Context, q *store.Queries, d store.Dispatch) (bool, error) {
	if d.RoleChain == "" {
		return false, nil
	}

	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return false, notFound(err, "task", d.TaskID)
	}
	if task.Runtime.Valid || task.Model.Valid {
		return false, nil
	}

	stored, err := dispatchRoleChain(d)
	if err != nil {
		return false, err
	}

	version, err := q.GetProfileVersion(ctx, d.ProfileVersionID.String)
	if err != nil {
		return false, notFound(err, "profile version", d.ProfileVersionID.String)
	}

	current, currentVersion, err := currentChain(ctx, q, task, version)
	switch {
	case errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) || errors.Is(err, profilestore.ErrRoleEntry):
		return false, nil
	case err != nil:
		return false, err
	}

	// d was read before SettleDispatch wrote FailurePolicyRefusal; set it so refusedVendors includes d's vendor.
	d.FailureClass = nullString(string(FailurePolicyRefusal))
	at := entryIndex(current, stored[d.ChainEntry.Int64-1])
	_, found, err := resolveRefusalFallback(ctx, q, task, d, stored, current, currentVersion, at, false)
	return found, err
}

// resolveRefusalFallback resolves the next entry in current after at whose vendor is identified and has not refused
// this Task (issue #1917). It returns ok=false when the Task is pinned, has approved external writes, or has no
// remaining unrefused different-vendor entry.
func resolveRefusalFallback(ctx context.Context, q *store.Queries, task store.Task, last store.Dispatch,
	stored, current []profilestore.RoleEntry, version store.ProfileVersion, at int, open bool,
) (resolved, bool, error) {
	if task.Runtime.Valid || task.Model.Valid {
		return resolved{}, false, nil
	}

	refused, err := refusedVendors(ctx, q, last)
	if err != nil {
		return resolved{}, false, err
	}

	return resolveNextEntry(ctx, q, task, stored, current, version, at, open, func(e profilestore.RoleEntry) bool {
		vendor := profilestore.ModelVendor(e.Runtime, e.Model)
		return vendor == "" || refused[vendor]
	})
}

// resolveNextEntry resolves the first entry of current after at that skip does not rule out and the node can run, for
// a Task a hand-off may move (no approved external write). ok is false when none is left.
func resolveNextEntry(ctx context.Context, q *store.Queries, task store.Task, stored, current []profilestore.RoleEntry,
	version store.ProfileVersion, at int, open bool, skip func(profilestore.RoleEntry) bool,
) (resolved, bool, error) {
	may, err := handoffWithoutApprovedWrites(ctx, q, task.ID)
	if err != nil || !may {
		return resolved{}, false, err
	}

	for index := max(at+1, 0); index < len(current); index++ {
		if skip(current[index]) {
			continue
		}

		r, err := resolveRoleEntry(ctx, q, version, task, current, index)
		if errors.Is(err, profilestore.ErrRoleEntry) {
			continue
		}
		if err != nil {
			return resolved{}, false, err
		}

		r.stored = stored
		r.fresh = len(stored) > 0 && entryIndex(stored, current[index]) < 0
		r.moved = true
		r.handoff = open
		return r, true, nil
	}

	return resolved{}, false, nil
}

func refusedVendorsOfTask(ctx context.Context, q *store.Queries, taskID string) (map[string]bool, error) {
	last, err := q.LastDispatchOfTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the last dispatch of task %s: %w", taskID, err)
	}
	return refusedVendors(ctx, q, last)
}

// refusedVendors collects the model vendor of every Dispatch of the Task that ended with FailurePolicyRefusal,
// walking backwards from last via PreviousDispatchOfTask.
func refusedVendors(ctx context.Context, q *store.Queries, last store.Dispatch) (map[string]bool, error) {
	refused := map[string]bool{}
	if last.ID == "" {
		return refused, nil
	}

	for cur := last; ; {
		if FailureClass(cur.FailureClass.String) == FailurePolicyRefusal {
			vendor, err := dispatchVendor(ctx, q, cur)
			if err != nil {
				return nil, err
			}
			if vendor != "" {
				refused[vendor] = true
			}
		}

		prev, err := q.PreviousDispatchOfTask(ctx, cur.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return refused, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading the previous dispatch of %s: %w", cur.ID, err)
		}
		cur = prev
	}
}

func dispatchVendor(ctx context.Context, q *store.Queries, d store.Dispatch) (string, error) {
	if d.RoleChain != "" {
		if stored, err := dispatchRoleChain(d); err == nil {
			entry := stored[d.ChainEntry.Int64-1]
			return profilestore.ModelVendor(entry.Runtime, entry.Model), nil
		}
	}

	conv, err := q.GetConversation(ctx, d.ConversationID)
	if err != nil {
		return "", notFound(err, "conversation", d.ConversationID)
	}
	return profilestore.ModelVendor(conv.Runtime, d.Model.String), nil
}
