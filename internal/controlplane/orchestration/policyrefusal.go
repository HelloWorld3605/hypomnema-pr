package orchestration

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/policyrefusal"
)

// refusalBlocks blocks the Task of a Dispatch the provider refused for its safety policy (issue #1413), the way a
// Task whose account needs a login is blocked: nothing retries it, the failure is not counted towards the breaker,
// and no backup, role-chain entry, account or model takes it over. Its status event tells the owner once what Codex
// shows beside such a refusal (codex-rs/tui/src/chatwidget/turn_runtime.rs, on_cyber_policy_error): the provider's
// own message, and where to ask for access; with them the model and the account, when known.
func refusalBlocks(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, conv store.Conversation,
	result *Result,
) error {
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

	account, err := refusedAccount(ctx, q, d, conv)
	if err != nil {
		return err
	}

	if account != "" {
		e.payload["account"] = account
	}

	if url := policyrefusal.AccessURL(policyrefusal.OfText(message)); url != "" {
		e.payload["access_url"] = url
	}

	return emit(ctx, q, now, e)
}

// refusedAccount is the account the refused request went out on: the Conversation's own, or behind the model
// gateway the one its usage row names; empty when neither is known.
func refusedAccount(ctx context.Context, q *store.Queries, d store.Dispatch, conv store.Conversation) (string, error) {
	if conv.AccountRef != profilestore.GatewayAccountRef {
		return conv.AccountRef, nil
	}

	rows, err := q.RefusedGatewayAccount(ctx, d.ID)
	if err != nil {
		return "", fmt.Errorf("reading the account that refused %s: %w", d.ID, err)
	}

	if len(rows) == 0 {
		return "", nil
	}

	return rows[0], nil
}
