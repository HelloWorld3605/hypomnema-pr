package clientapi

import (
	"context"
	"slices"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

func (s *Server) GetRoleRouting(ctx context.Context, _ openapi.GetRoleRoutingRequestObject,
) (openapi.GetRoleRoutingResponseObject, error) {
	source, err := s.svc.Profiles().RoleRouting(ctx)
	if err != nil {
		return nil, err
	}
	return openapi.GetRoleRouting200JSONResponse{Source: source}, nil
}

// GetRoleRoutingChains returns the effective role routing chains from the database, enriched with each entry's
// vendor display name (when known) and live provider/account usability state (issue #2021).
func (s *Server) GetRoleRoutingChains(ctx context.Context, _ openapi.GetRoleRoutingChainsRequestObject,
) (openapi.GetRoleRoutingChainsResponseObject, error) {
	ctx = subscription.WithAccountsRead(ctx)

	roles, err := s.svc.Profiles().RoleRoutingChains(ctx)
	if err != nil {
		return nil, err
	}

	providers, err := s.svc.Profiles().ListProviders(ctx)
	if err != nil {
		return nil, err
	}
	providerByName := make(map[string]profilestore.Provider, len(providers))
	for _, p := range providers {
		providerByName[p.Name] = p
	}

	accounts, err := s.listAccounts(ctx)
	if err != nil {
		return nil, err
	}
	accountsByRuntime := make(map[string][]subscription.Account)
	for _, a := range accounts {
		accountsByRuntime[a.Runtime] = append(accountsByRuntime[a.Runtime], a)
	}

	type availabilityKey struct {
		provider  string
		freeModel bool
	}
	type freeKey struct {
		kind  string
		model string
	}

	now := s.now()
	freeCache := make(map[freeKey]bool)
	isFreeModel := func(p profilestore.Provider, hasProvider bool, model string) bool {
		if !hasProvider || p.Kind != profilestore.ProviderOpenCodeGo || s.gatewayModels == nil {
			return false
		}
		k := freeKey{kind: p.Kind, model: model}
		if free, hit := freeCache[k]; hit {
			return free
		}
		free := s.gatewayModels.ServedFree(ctx, p.Kind, model)
		freeCache[k] = free
		return free
	}

	stateCache := make(map[availabilityKey]roleEntryAvailability, len(providers))
	stateOf := func(providerName, model string) (profilestore.Provider, bool, roleEntryAvailability) {
		p, ok := providerByName[providerName]
		freeModel := isFreeModel(p, ok, model)
		k := availabilityKey{provider: providerName, freeModel: freeModel}
		if cached, hit := stateCache[k]; hit {
			return p, ok, cached
		}
		avail := roleProviderAvailability(p, ok, accountsByRuntime, now, freeModel)
		stateCache[k] = avail
		return p, ok, avail
	}

	out := openapi.RoleRoutingChains{Roles: make([]openapi.RoleRoutingRole, 0, len(roles))}
	for _, role := range roles {
		chains := make([]openapi.RoleRoutingChain, 0, len(role.Chains))
		for _, chain := range role.Chains {
			entries := make([]openapi.RoleRoutingEntry, 0, len(chain.Entries))
			for _, e := range chain.Entries {
				p, hasProvider, avail := stateOf(e.Provider, e.Model)
				entry := openapi.RoleRoutingEntry{
					Runtime:       e.Runtime,
					Provider:      e.Provider,
					Model:         e.Model,
					Effort:        opt(e.Effort),
					State:         avail.state,
					CoolingUntil:  avail.coolingUntil,
					CoolingCode:   avail.coolingCode,
					CoolingReason: avail.coolingReason,
				}
				if hasProvider {
					entry.ProviderKind = ptr(p.Kind)
					if s.gatewayModels != nil {
						if name, ok := s.gatewayModels.ServedName(ctx, p.Kind, e.Model); ok {
							entry.DisplayName = &name
						}
					}
					if entry.DisplayName == nil &&
						(p.Kind == profilestore.ProviderOpenCodeGo || p.Kind == profilestore.ProviderOpenCodeFree) {
						if name, ok := prices.DisplayName(p.Kind, e.Model); ok {
							entry.DisplayName = &name
						}
					}
				}
				entries = append(entries, entry)
			}
			chains = append(chains, openapi.RoleRoutingChain{Kind: openapi.TaskKind(chain.Kind), Entries: entries})
		}
		out.Roles = append(out.Roles, openapi.RoleRoutingRole{Role: role.Role, Chains: chains})
	}

	return openapi.GetRoleRoutingChains200JSONResponse(out), nil
}

type roleEntryAvailability struct {
	state         openapi.RoleRoutingEntryState
	coolingUntil  *time.Time
	coolingCode   *openapi.CoolingCode
	coolingReason *string
}

// roleProviderAvailability classifies whether a provider has a usable account right now, matching the Accounts
// page's states (web/src/features/models/models-state.ts: subscriptionState and apiProviderState).
func roleProviderAvailability(
	p profilestore.Provider,
	hasProvider bool,
	accountsByRuntime map[string][]subscription.Account,
	now time.Time,
	freeModel bool,
) roleEntryAvailability {
	if !hasProvider {
		return roleEntryAvailability{state: openapi.RoleRoutingEntryNoAccount}
	}

	if runtime, ok := profilestore.AccountRuntime(p.Kind); ok {
		accs := accountsByRuntime[runtime]
		if len(accs) == 0 {
			return roleEntryAvailability{state: openapi.RoleRoutingEntryNoAccount}
		}

		if slices.ContainsFunc(accs, func(a subscription.Account) bool {
			return accountCanServeNow(a, now, freeModel)
		}) {
			return roleEntryAvailability{state: openapi.RoleRoutingEntryReady}
		}

		if slices.ContainsFunc(accs, func(a subscription.Account) bool {
			return a.OffCode == string(openapi.AccountOffCodeWorkspaceDeactivated)
		}) {
			return roleEntryAvailability{state: openapi.RoleRoutingEntryWorkspaceDeactivated}
		}

		if !slices.ContainsFunc(accs, func(a subscription.Account) bool {
			return a.Status != orchestration.AccountDisabled
		}) {
			return roleEntryAvailability{state: openapi.RoleRoutingEntryDisabled}
		}

		var earliest *subscription.Account
		var earliestUntil *time.Time
		for i := range accs {
			a := &accs[i]
			until := accountCoolingUntil(*a, freeModel)
			if a.Status != orchestration.AccountActive || until == nil || !until.After(now) {
				continue
			}
			if earliest == nil || until.Before(*earliestUntil) {
				earliest = a
				earliestUntil = until
			}
		}
		if earliest != nil {
			code := openapi.CoolingCode(earliest.CoolingCode)
			if !code.Valid() {
				code = openapi.CoolingUnknown
			}
			avail := roleEntryAvailability{
				state:        openapi.RoleRoutingEntryCooling,
				coolingUntil: earliestUntil,
				coolingCode:  &code,
			}
			if earliest.CoolingReason != "" {
				avail.coolingReason = ptr(earliest.CoolingReason)
			}
			return avail
		}

		if slices.ContainsFunc(accs, func(a subscription.Account) bool {
			return a.Status == orchestration.AccountActive && a.Verification != nil
		}) {
			return roleEntryAvailability{state: openapi.RoleRoutingEntryNeedsVerification}
		}

		return roleEntryAvailability{state: openapi.RoleRoutingEntryNeedsSignIn}
	}

	if p.Kind == profilestore.ProviderAnthropic ||
		p.Kind == profilestore.ProviderOpenAICompatible ||
		p.Kind == profilestore.ProviderAnthropicCompatible {
		if p.APIKeyRef == "" {
			return roleEntryAvailability{state: openapi.RoleRoutingEntryNoKey}
		}
		return roleEntryAvailability{state: openapi.RoleRoutingEntryReady}
	}

	return roleEntryAvailability{state: openapi.RoleRoutingEntryReady}
}

func accountCanServeNow(a subscription.Account, now time.Time, freeModel bool) bool {
	if a.Status != orchestration.AccountActive || a.OffCode != "" {
		return false
	}
	if a.State != "" && a.State != subscription.StateActive {
		return false
	}
	if a.Verification != nil {
		return false
	}
	if until := accountCoolingUntil(a, freeModel); until != nil && until.After(now) {
		return false
	}
	return true
}

// accountCoolingUntil returns until when an account rests for a model, mirroring subscription.restOf (issues #1424,
// #2107): an OpenCode Go key resting on usage_limit still serves free models, whereas any other rest holds it for free
// models too.
func accountCoolingUntil(a subscription.Account, freeModel bool) *time.Time {
	if a.CoolingUntil == nil {
		return nil
	}
	if freeModel && a.Runtime == subscription.OpenCodeGoRuntime && a.CoolingCode == string(openapi.CoolingUsageLimit) {
		return nil
	}
	return a.CoolingUntil
}

func (s *Server) PutRoleRouting(ctx context.Context, req openapi.PutRoleRoutingRequestObject,
) (openapi.PutRoleRoutingResponseObject, error) {
	if err := s.svc.Profiles().ApplyRoleRouting(ctx, req.Body.Source); err != nil {
		return nil, err
	}
	return openapi.PutRoleRouting204Response{}, nil
}

func (s *Server) GetRoleMetrics(ctx context.Context, req openapi.GetRoleMetricsRequestObject,
) (openapi.GetRoleMetricsResponseObject, error) {
	metrics, err := s.svc.RoleMetrics(ctx, val(req.Params.Since))
	if err != nil {
		return nil, err
	}
	out := make(openapi.GetRoleMetrics200JSONResponse, 0, len(metrics))
	for _, metric := range metrics {
		out = append(out, openapi.RoleMetric{
			Role: metric.Role, Kind: openapi.TaskKind(metric.Kind), Runtime: metric.Runtime, Model: metric.Model,
			ChainEntry: metric.ChainEntry, Attempts: metric.Attempts, Succeeded: metric.Succeeded, Failed: metric.Failed,
			CostMicros: metric.CostMicros, Unpriced: metric.Unpriced,
		})
	}
	return out, nil
}
