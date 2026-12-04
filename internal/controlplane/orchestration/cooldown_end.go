package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Ending an account's usage-limit cooldown early (issue #1438). The account's quota came back before the time its
// cooldown names: a limit reset was used, or the quota came back at the vendor. OmniRoute releases the local quota
// cooldown a confirmed reset leaves behind (src/lib/usage/resetCreditCooldownRelease.ts), and clears it only when it
// is unchanged (clearConnectionErrorIfUnchanged): a 429 that came meanwhile keeps the account out of use.

// CoolingUsageLimit is the code of a cooldown on a used-up plan window or allowance (modelgateway.CoolingUsageLimit).
const CoolingUsageLimit = "usage_limit"

// ErrCooldownChanged is returned when an account's cooldown is no longer the one read: a newer limit came meanwhile,
// and it stays.
var ErrCooldownChanged = fmt.Errorf("%w: the account met a limit again meanwhile, so it stays out of use", ErrConflict)

// Cooldown is an account's cooldown as it was read. Revision tells two writes with the same until, code and reason
// apart: each write raises it.
type Cooldown struct {
	Runtime    string
	AccountRef string
	Until      time.Time
	Code       string
	Reason     string
	Revision   int64
}

// EndedCooldown is what ending a cooldown let go on: the gateway's models no longer held back on a route, and the
// Tasks no longer waiting for the cooldown's time.
type EndedCooldown struct {
	Models []string
	Tasks  []string
}

// AccountCooldown is an account's cooldown now; false when it has none.
func (s *Service) AccountCooldown(ctx context.Context, runtime, id string) (Cooldown, bool, error) {
	row, err := s.read().GetCooldown(ctx, store.GetCooldownParams{
		Runtime: runtime, AccountRef: id, Now: s.clock.Now().UnixMilli(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Cooldown{}, false, nil
	}

	if err != nil {
		return Cooldown{}, false, fmt.Errorf("reading the cooldown of account %s: %w", id, err)
	}

	return Cooldown{
		Runtime: row.Runtime, AccountRef: row.AccountRef, Until: millis(row.Until), Code: row.Code,
		Reason: row.Reason, Revision: row.Revision,
	}, true, nil
}

// EndUsageCooldown ends an account's usage-limit cooldown, the one read as seen, and in the same transaction the
// waits it caused, so that work held back by it goes on:
//
//   - the gateway's word that a model is free again only at the cooldown's time (gateway_model_cooling), for a model
//     with a target the account serves. The gateway writes the first moment an account of the model's targets is
//     free (modelgateway coolingResponse, recordResponsesCooling): one at exactly the cooldown's until is this
//     account's. One at another time is another account's, or a model's own rest, and stays;
//   - the stored wait of a ready Task whose last Dispatch ran through the gateway on such a model and ended on a rate
//     limit at the cooldown's time (resolve's gatewayUntil, afterSettle's not_before). A retry's back-off, a wait for
//     another time and a running fallback's times stay.
//
// serves says whether the account serves a model of its subscription by the provider's name for it. A cooldown that
// is not seen's any more, even one with the same until, code and reason, or that is not a usage limit, ends nothing:
// ErrCooldownChanged.
func (s *Service) EndUsageCooldown(ctx context.Context, seen Cooldown, serves func(upstream string) bool,
) (EndedCooldown, error) {
	var ended EndedCooldown

	if seen.Code != CoolingUsageLimit {
		return ended, fmt.Errorf("%w: the account rests for %s, not a used-up limit", ErrConflict, seen.Code)
	}

	until := seen.Until.UnixMilli()

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		ended = EndedCooldown{}

		n, err := q.DeleteCooldownIfUnchanged(ctx, store.DeleteCooldownIfUnchangedParams{
			Runtime: seen.Runtime, AccountRef: seen.AccountRef, Until: until, Code: seen.Code, Reason: seen.Reason,
			Revision: seen.Revision,
		})
		if err != nil {
			return fmt.Errorf("ending the cooldown of account %s: %w", seen.AccountRef, err)
		}

		if n != 1 {
			return ErrCooldownChanged
		}

		// A wait stored at another time than this cooldown's is left here, and the account's freed time makes it
		// stale in placement, which lets one Task ask (issue #1424, placement.freedSince).
		if err := q.MarkAccountFreed(ctx, store.MarkAccountFreedParams{
			Now: sql.NullInt64{Int64: now, Valid: true}, ID: seen.AccountRef,
		}); err != nil {
			return fmt.Errorf("recording that account %s serves again: %w", seen.AccountRef, err)
		}

		served := modelsServed{q: q, runtime: seen.Runtime, serves: serves, known: map[string]bool{}}

		facts, err := q.ListGatewayModelCoolingUntil(ctx, until)
		if err != nil {
			return fmt.Errorf("reading the gateway's waits until %d: %w", until, err)
		}

		for _, fact := range facts {
			ok, err := served.by(ctx, fact.Model)
			if err != nil {
				return err
			}

			if !ok {
				continue
			}

			if _, err := q.DeleteGatewayModelCoolingUntil(ctx, store.DeleteGatewayModelCoolingUntilParams{
				Route: fact.Route, Model: fact.Model, ResetsAt: until,
			}); err != nil {
				return fmt.Errorf("ending the gateway's wait for %s: %w", fact.Model, err)
			}

			ended.Models = append(ended.Models, fact.Model)
		}

		waiting, err := q.ListGatewayTasksWaitingUntil(ctx, store.ListGatewayTasksWaitingUntilParams{
			AccountRef: profilestore.GatewayAccountRef, ResetsAt: sql.NullInt64{Int64: until, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("reading the tasks waiting until %d: %w", until, err)
		}

		for _, w := range waiting {
			ok, err := served.by(ctx, w.Model.String)
			if err != nil {
				return err
			}

			if !ok {
				continue
			}

			if err := q.ClearDispatchReset(ctx, store.ClearDispatchResetParams{
				ID: w.DispatchID, ResetsAt: sql.NullInt64{Int64: until, Valid: true},
			}); err != nil {
				return fmt.Errorf("ending the wait of dispatch %s: %w", w.DispatchID, err)
			}

			if err := q.ClearTaskNotBefore(ctx, store.ClearTaskNotBeforeParams{
				Now: now, ID: w.TaskID, NotBefore: sql.NullInt64{Int64: until, Valid: true},
			}); err != nil {
				return fmt.Errorf("ending the wait of task %s: %w", w.TaskID, err)
			}

			ended.Tasks = append(ended.Tasks, w.TaskID)
		}

		return nil
	})

	return ended, err
}

// modelsServed says whether an account serves a gateway model: one of the model's targets is on a provider of the
// account's subscription (profilestore.SubscriptionRuntime) and the account serves the target's model. A model of the gateway's
// table has its targets there; any other name is "<provider>/<model>", a subscription's own model (modelgateway
// subscriptionModel).
type modelsServed struct {
	q       *store.Queries
	runtime string
	serves  func(upstream string) bool
	known   map[string]bool
}

func (m modelsServed) by(ctx context.Context, model string) (bool, error) {
	if ok, seen := m.known[model]; seen {
		return ok, nil
	}

	ok, err := m.find(ctx, model)
	if err != nil {
		return false, err
	}

	m.known[model] = ok

	return ok, nil
}

func (m modelsServed) find(ctx context.Context, model string) (bool, error) {
	if model == "" {
		return false, nil
	}

	inTable, err := m.q.GatewayModelExists(ctx, model)
	if err != nil {
		return false, fmt.Errorf("reading gateway model %s: %w", model, err)
	}

	if inTable > 0 {
		targets, err := m.q.ListGatewayModelTargetKinds(ctx, model)
		if err != nil {
			return false, fmt.Errorf("reading the targets of gateway model %s: %w", model, err)
		}

		for _, t := range targets {
			if rt, ok := profilestore.SubscriptionRuntime(t.Kind); ok && rt == m.runtime && m.serves(t.UpstreamModel) {
				return true, nil
			}
		}

		return false, nil
	}

	provider, upstream, found := strings.Cut(model, "/")
	if !found || upstream == "" {
		return false, nil
	}

	p, err := m.q.GetProvider(ctx, provider)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading provider %s: %w", provider, err)
	}

	rt, ok := profilestore.SubscriptionRuntime(p.Kind)

	return ok && rt == m.runtime && m.serves(upstream), nil
}
