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

	now := s.now()
	stateCache := make(map[string]roleEntryAvailability, len(providers))
	stateOf := func(providerName string) (profilestore.Provider, bool, roleEntryAvailability) {
		p, ok := providerByName[providerName]
		if cached, hit := stateCache[providerName]; hit {
			return p, ok, cached
		}
		avail := roleProviderAvailability(p, ok, accountsByRuntime, now)
		stateCache[providerName] = avail
		return p, ok, avail
	}

	out := openapi.RoleRoutingChains{Roles: make([]openapi.RoleRoutingRole, 0, len(roles))}
	for _, role := range roles {
		chains := make([]openapi.RoleRoutingChain, 0, len(role.Chains))
		for _, chain := range role.Chains {
			entries := make([]openapi.RoleRoutingEntry, 0, len(chain.Entries))
			for _, e := range chain.Entries {
				p, hasProvider, avail := stateOf(e.Provider)
				entry := openapi.RoleRoutingEntry{
					Runtime:       e.Runtime,
					Provider:      e.Provider,
					Model:         e.Model,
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
			chains = append(chains, openapi.RoleRoutingChain{
				Kind:    openapi.TaskKind(chain.Kind),
				Effort:  chain.Effort,
				Entries: entries,
			})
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
			return accountCanServeNow(a, now)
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
		for i := range accs {
			a := &accs[i]
			if a.Status != orchestration.AccountActive || a.CoolingUntil == nil || !a.CoolingUntil.After(now) {
				continue
			}
			if earliest == nil || a.CoolingUntil.Before(*earliest.CoolingUntil) {
				earliest = a
			}
		}
		if earliest != nil {
			code := openapi.CoolingCode(earliest.CoolingCode)
			if !code.Valid() {
				code = openapi.CoolingUnknown
			}
			avail := roleEntryAvailability{
				state:        openapi.RoleRoutingEntryCooling,
				coolingUntil: earliest.CoolingUntil,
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

func accountCanServeNow(a subscription.Account, now time.Time) bool {
	if a.Status != orchestration.AccountActive || a.OffCode != "" {
		return false
	}
	if a.State != "" && a.State != subscription.StateActive {
		return false
	}
	if a.Verification != nil {
		return false
	}
	if a.CoolingUntil != nil && a.CoolingUntil.After(now) {
		return false
	}
	return true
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
