package modelgateway

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// A worker that calls its model from its node, with no gateway between (the native agy worker, issue #2118), spends
// tokens the gateway never sees. Its node reports each turn's usage as the turn ends (omp attaches a turn's usage at
// its end, step-writer.ts:92-108), and each turn is recorded here as a row beside the gateway's own requests (Hermes
// makes ACP turns ordinary usage rows, docs/acp-usage-telemetry.md), priced as the gateway prices its Antigravity
// requests (#2001), so the Usage page, the accounts' and the models' shares count them; its source tells it apart.
// The figures are consumption summed over agy's own model calls, never a context's size.

// UsageSource is who reported a usage row (issue #2118).
type UsageSource string

// Sources.
const (
	// UsageSourceGateway: a request the gateway served.
	UsageSourceGateway UsageSource = "gateway"
	// UsageSourceWorker: a turn of a worker that called its model from its node, with no gateway between (agy).
	UsageSourceWorker UsageSource = "worker"
)

// WorkerTurn is one turn of a worker that called its model from its node (issue #2118): its number in the Dispatch,
// when it ended and how long it took, the provider and model it ran on, the account, and what it spent as agy
// reports it.
type WorkerTurn struct {
	Turn          int
	At            time.Time
	Duration      time.Duration
	Provider      string
	ProviderKind  string
	UpstreamModel string
	AccountID     string
	Usage         nodeproto.Usage
}

// RecordWorkerTurn records a turn of a Dispatch's worker as a usage row on the Dispatch's key, made for its use and
// revoked at once when it has none (DispatchUsageKey), and adds it to the daily ledger. A turn already recorded, from
// a report sent again after a restart, is left as it is: its row's id is its Dispatch's and its number.
func (s *Service) RecordWorkerTurn(ctx context.Context, dispatchID string, t WorkerTurn) error {
	key, err := s.DispatchUsageKey(ctx, dispatchID)
	if err != nil {
		return err
	}

	at := t.At
	if at.IsZero() {
		at = s.clock.Now()
	}

	model := t.Provider
	if t.UpstreamModel != "" {
		model += "/" + t.UpstreamModel
	}

	u := Usage{
		ID: workerUsageID(dispatchID, t.Turn), KeyID: key.ID, KeyName: key.Name, Model: model, Provider: t.Provider,
		UpstreamModel: t.UpstreamModel, Attempts: 1, Outcome: OutcomeOK, AccountID: t.AccountID,
		Tokens: agyTokens(t.Usage), Duration: t.Duration, Source: UsageSourceWorker, CreatedAt: at,
	}
	s.priceWithKind(ctx, &u, t.ProviderKind)
	kind := t.ProviderKind
	if kind == "" {
		kind = s.providerKindFor(ctx, nil, u.Provider, u.Model)
	}
	u.Effort = usageEffort(kind, "", u.UpstreamModel, u.Model)

	return s.write(ctx, func(q *store.Queries, _ int64) error {
		ms := u.CreatedAt.UnixMilli()

		added, err := q.InsertWorkerUsage(ctx, store.InsertWorkerUsageParams{
			ID: u.ID, KeyID: u.KeyID, Model: u.Model, Provider: u.Provider, UpstreamModel: u.UpstreamModel,
			PromptTokens: u.Tokens.Prompt, CompletionTokens: u.Tokens.Completion, CachedTokens: u.Tokens.Cached,
			ReasoningTokens: u.Tokens.Reasoning, DurationMs: u.Duration.Milliseconds(), AccountID: u.AccountID,
			CacheWriteTokens: u.Tokens.CacheWrite, CostMicros: nullable(u.CostMicros), PricedModel: u.PricedModel,
			Effort: nullableText(u.Effort), CreatedAt: ms,
		})
		if err != nil {
			return fmt.Errorf("recording the worker turn %s: %w", u.ID, err)
		}

		if added == 0 {
			return nil
		}

		if err := q.AddGatewayUsageDaily(ctx, daily(u, ms)); err != nil {
			return fmt.Errorf("adding the worker turn %s to the daily ledger: %w", u.ID, err)
		}

		return nil
	})
}

// workerUsageID is a worker turn's row id, the same for every report that names the turn.
func workerUsageID(dispatchID string, turn int) string {
	return "gwu_" + dispatchID + "_" + strconv.Itoa(turn)
}
