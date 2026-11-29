package orchestration

import (
	"context"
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
