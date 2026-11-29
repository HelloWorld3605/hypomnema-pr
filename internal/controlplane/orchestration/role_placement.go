package orchestration

import (
	"context"
	"errors"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

func (p *placement) roleCoolingUntil(r resolved) int64 {
	if r.gateway {
		return p.gatewayCoolingUntil(r)
	}
	var earliest int64
	for _, account := range p.accounts {
		if account.Runtime != r.runtime || AccountStatus(account.Status) != AccountActive || !runsOnNode(account) {
			continue
		}
		until := p.cooling[[2]string{r.runtime, account.ID}]
		if until == 0 {
			return 0
		}
		if earliest == 0 || until < earliest {
			earliest = until
		}
	}
	return earliest
}

// asksAlone reports whether a Task moved to an entry its chain did not have must wait for the Task that asks the
// entry's model first (issue #1446): while a gateway Dispatch of the model has no answer, the others wait, as a stale
// wait lets one Task ask at a time (#1424, gatewayCoolingUntil, litellm's half-open breaker). The first answer, or the
// gateway's 429 that writes a wait for the model, ends it.
func (p *placement) asksAlone(r resolved) bool {
	return r.fresh && r.gateway && !p.mayAsk(r.model, 0)
}

func placeRoleBackup(ctx context.Context, q *store.Queries, p *placement, task store.Task, current resolved, host where,
	recentExpiries map[string]bool, reason string,
) (*DispatchSpec, resolved, string, error) {
	if task.Runtime.Valid || task.Model.Valid || current.routingAt+1 >= len(current.routing) {
		return nil, current, reason, nil
	}
	conv, open, err := openConversation(ctx, q, task.ID)
	if err != nil {
		return nil, current, reason, err
	}
	started := conv.ID != ""
	until := p.roleCoolingUntil(current)
	if until == 0 && task.NotBefore.Int64 > p.now {
		until = task.NotBefore.Int64 // a rate limit's not_before holds it on its entry (issue #1446)
	}
	if until == 0 && !(open && reason == ReasonNoAccount) {
		return nil, current, reason, nil
	}
	if started {
		if !open {
			return nil, current, reason, nil
		}
		may, err := mayHandOff(ctx, q, task)
		if err != nil || !may {
			return nil, current, reason, err
		}
	}
	version, err := q.GetProfileVersion(ctx, current.versionID)
	if err != nil {
		return nil, current, reason, err
	}
	worked, err := answeredModels(ctx, q, task.ID)
	if err != nil {
		return nil, current, reason, err
	}
	// The entries after its own in the routing as it is now (issue #1446), each model that answered the Task left out,
	// as omp moves to each fallback once.
	for index := current.routingAt + 1; index < len(current.routing); index++ {
		backup, err := resolveRoleEntry(ctx, q, version, task, current.routing, index)
		if errors.Is(err, profilestore.ErrRoleEntry) {
			reason = err.Error()
			continue
		}
		if err != nil {
			return nil, current, reason, err
		}
		if worked[[2]string{backup.runtime, backup.model}] ||
			backup.runtime == current.runtime && backup.model == current.model {
			continue
		}
		backup.stored = current.stored
		backup.fresh = len(current.stored) > 0 && entryIndex(current.stored, current.routing[index]) < 0
		if p.roleCoolingUntil(backup) != 0 {
			continue
		}
		var spec *DispatchSpec
		if started {
			var wait string
			spec, wait = placeHandoff(p, conv, backup, host.asking(backup))
			if wait != "" {
				return nil, current, wait, nil
			}
			if spec == nil {
				reason = "role handoff unavailable: " + backup.runtime + "/" + backup.model
				continue
			}
		} else {
			var wait string
			spec, wait = placeNew(p, task, backup, host.asking(backup), recentExpiries)
			if spec == nil {
				reason = wait
				continue
			}
		}
		backup.fallbackFor, backup.fallbackUntil, backup.handoff = task.Profile, max(until, task.UpdatedAt), started
		return spec, backup, "", nil
	}
	return nil, current, reason, nil
}
