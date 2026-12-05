package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// gatewaySecrets gives the gateway a provider's key from the vault. A
// provider served by the gateway keeps its key there and names it as
// vault:<name>; an environment variable or a file is for a CLI on its own
// machine, not for the control plane.
func gatewaySecrets(v *vault.Service) modelgateway.Secrets {
	return func(ctx context.Context, ref string) (string, error) {
		name, ok := vault.NameFromRef(ref)
		if !ok {
			return "", fmt.Errorf("%w: api_key_ref %q is not vault:<name>", modelgateway.ErrInvalid, ref)
		}

		opened, err := v.Open(ctx, name)
		if err != nil {
			return "", err
		}

		return opened.Payload[vault.KeyValue], nil
	}
}

// gatewayLimitReadings adapts modelgateway's stored limit readings into subscription.LimitReadingLoader so
// subscription.Service.LoadLimitHistory can restore windows at startup without coupling the two packages (issue #1826).
func gatewayLimitReadings(gateway *modelgateway.Service) subscription.LimitReadingLoader {
	return func(ctx context.Context) ([]subscription.LimitReading, error) {
		readings, err := gateway.StoredLimitReadings(ctx)
		if err != nil {
			return nil, err
		}

		restored := make([]subscription.LimitReading, 0, len(readings))
		for _, r := range readings {
			restored = append(restored, subscription.LimitReading{
				AccountID: r.AccountID, WindowName: r.WindowName, UsedPercent: r.UsedPercent,
				ResetsAt: r.ResetsAt, ReadAt: r.ReadAt,
			})
		}

		return restored, nil
	}
}

// gatewayAccounts gives the gateway's built-in providers the accounts logged
// in on the control plane.
type gatewayAccounts struct{ subs *subscription.Service }

var (
	_ modelgateway.WorkspaceAccounts = gatewayAccounts{}
	_ modelgateway.LimitRefresher    = gatewayAccounts{}
)

func (g gatewayAccounts) Token(
	ctx context.Context, runtime, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	return accountToken(g.subs.Token(keyAccounts(ctx), runtime, session, skip...))
}

// TokenFor is Token for a request for a model: only the accounts whose vendor lists it, when one does (issue #814).
func (g gatewayAccounts) TokenFor(
	ctx context.Context, runtime, model, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	return accountToken(g.subs.TokenFor(keyAccounts(listDeadline(ctx)), runtime, model, session, skip...))
}

// keyAccounts gives the subscriptions the only accounts the gateway's request may use: its key's own (issue #1277),
// and says when the request is for a model OpenCode Go gives free, which a key resting on its used-up allowance still
// serves (issue #1424).
func keyAccounts(ctx context.Context) context.Context {
	if modelgateway.FreeModel(ctx) {
		ctx = subscription.WithFreeModel(ctx)
	}

	if ids, ok := modelgateway.KeyAccounts(ctx); ok {
		return subscription.WithAccounts(ctx, ids)
	}

	return ctx
}

// listDeadline gives the subscriptions the moment the gateway's request stops waiting for the accounts' lists of
// models: one bound for the whole request (issue #814).
func listDeadline(ctx context.Context) context.Context {
	if t, ok := modelgateway.AccountWaitEnds(ctx); ok {
		return subscription.WithListDeadline(ctx, t)
	}

	return ctx
}

func (g gatewayAccounts) FirstFree(
	ctx context.Context, runtime string, modelReset func(string) modelgateway.Rest,
) (modelgateway.Rest, error) {
	var perModel func(string) subscription.Rest
	if modelReset != nil {
		perModel = func(account string) subscription.Rest {
			rest := modelReset(account)

			return subscription.Rest{Until: rest.Until, Code: string(rest.Code), Reason: rest.Reason}
		}
	}

	rest, err := g.subs.FirstFree(keyAccounts(ctx), runtime, perModel)

	return modelgateway.Rest{Until: rest.Until, Code: modelgateway.CoolingCode(rest.Code), Reason: rest.Reason}, err
}

func (g gatewayAccounts) Quota(ctx context.Context, accountID string) (map[string]float64, error) {
	return g.subs.Quota(ctx, accountID)
}

// UsedUpUntil says until when a window of a model's Antigravity group is used up (issue #576).
func (g gatewayAccounts) UsedUpUntil(ctx context.Context, accountID, model string) time.Time {
	return g.subs.UsedUpUntil(ctx, accountID, model)
}

// QuotaCutoffUntil says until when a window of a model's Antigravity group is at or below the quota cutoff, two
// percent left (issue #1841, OmniRoute's quotaPreflight.ts).
func (g gatewayAccounts) QuotaCutoffUntil(ctx context.Context, accountID, model string) time.Time {
	return g.subs.QuotaCutoffUntil(ctx, accountID, model)
}

func (g gatewayAccounts) NoteQuota(accountID string, left float64) {
	g.subs.NoteQuota(accountID, left)
}

func (g gatewayAccounts) NoteAnswer(runtime, accountID string, h http.Header) {
	g.subs.NoteAnswer(runtime, accountID, h)
}

// RefreshLimits reads an account's limits now, throttled, after a used-up
// window named no reset (issue #1826).
func (g gatewayAccounts) RefreshLimits(ctx context.Context, accountID string) error {
	return g.subs.RefreshLimits(ctx, accountID)
}

// Serves says an account can still be sent a request for a model (issue #814).
func (g gatewayAccounts) Serves(ctx context.Context, accountID, model string) bool {
	return g.subs.Serves(ctx, accountID, model)
}

// TokenAfterRefusalFor is TokenAfterRefusal for a request for a model (issue #814).
func (g gatewayAccounts) TokenAfterRefusalFor(
	ctx context.Context, refused modelgateway.AccountToken, model string,
) (modelgateway.AccountToken, error) {
	return accountToken(g.subs.TokenAfterRefusalFor(ctx, subsToken(refused), model))
}

// cannotRenew says a credential can never be renewed in the gateway's words (issue #1763): its refresh token was
// refused for good, or it is a Claude setup token, which has none.
func cannotRenew(err error) error {
	if errors.Is(err, subscription.ErrRefreshTokenDead) || errors.Is(err, subscription.ErrSetupToken) {
		return fmt.Errorf("%w: %w", modelgateway.ErrCannotRenew, err)
	}

	return err
}

func (g gatewayAccounts) TokenAfterRefusal(
	ctx context.Context, refused modelgateway.AccountToken,
) (modelgateway.AccountToken, error) {
	token, err := g.subs.TokenAfterRefusal(ctx, subsToken(refused))
	if errors.Is(err, subscription.ErrTokenUnavailable) || errors.Is(err, subscription.ErrSetupToken) {
		return modelgateway.AccountToken{}, fmt.Errorf("%w: %w", modelgateway.ErrTokenUnavailable, cannotRenew(err))
	}
	return accountToken(token, err)
}

func (g gatewayAccounts) MarkTokenRefused(ctx context.Context, refused modelgateway.AccountToken) error {
	return g.subs.MarkTokenRefused(ctx, subsToken(refused))
}

func (g gatewayAccounts) CoolDown(
	ctx context.Context, runtime, accountID string, until time.Time, code modelgateway.CoolingCode, reason string,
) error {
	return g.subs.CoolDown(ctx, runtime, accountID, until, string(code), reason)
}

// TakeWorkspaceOff takes an account and every account of its workspace out of use after the vendor said the workspace
// was deactivated (issue #1414).
func (g gatewayAccounts) TakeWorkspaceOff(ctx context.Context, runtime, accountID, reason string) error {
	return g.subs.TakeWorkspaceOff(ctx, runtime, accountID, reason)
}

// TakeAccountOff takes one account out of use after its vendor refused it for good (issue #1763).
func (g gatewayAccounts) TakeAccountOff(ctx context.Context, runtime string, token modelgateway.AccountToken,
	reason string,
) (bool, error) {
	return g.subs.TakeAccountOff(ctx, runtime, token.AccountID, token.Version, reason)
}

// NeedsVerification marks an account Google wants verified (issue #822).
func (g gatewayAccounts) NeedsVerification(
	ctx context.Context, token modelgateway.AccountToken, url, message string,
) (time.Time, error) {
	return g.subs.NeedsVerification(ctx, subsToken(token), url, message)
}

func (g gatewayAccounts) CheckVerification(ctx context.Context, token modelgateway.AccountToken) error {
	_, err := accountToken(subscription.Token{}, g.subs.CheckVerification(ctx, subsToken(token)))

	return err
}

// Verified clears that mark once a call works under the account.
func (g gatewayAccounts) Verified(ctx context.Context, token modelgateway.AccountToken) error {
	return g.subs.Verified(ctx, subsToken(token))
}

// Appeal keeps the link Google gave to appeal an account it suspended for its terms (issue #1841).
func (g gatewayAccounts) Appeal(ctx context.Context, token modelgateway.AccountToken, url string) error {
	return g.subs.Appeal(ctx, subsToken(token), url)
}

// AppealCleared forgets that link once a call works under the account (issue #1841).
func (g gatewayAccounts) AppealCleared(ctx context.Context, token modelgateway.AccountToken) error {
	return g.subs.AppealCleared(ctx, subsToken(token))
}

func subsToken(token modelgateway.AccountToken) subscription.Token {
	return subscription.Token{
		AccountID: token.AccountID, ExternalID: token.ExternalID, Version: token.Version,
		VerificationRetry: token.VerificationRetry, AppealURL: token.AppealURL,
	}
}

// accountToken says a subscription's answer in the gateway's words.
func accountToken(t subscription.Token, err error) (modelgateway.AccountToken, error) {
	var (
		cooling *subscription.CoolingError
		verify  *subscription.VerificationError
	)

	switch {
	case errors.As(err, &verify):
		return modelgateway.AccountToken{}, fmt.Errorf("%w: %w", modelgateway.ErrAccountResting, err)
	case errors.As(err, &cooling):
		return modelgateway.AccountToken{}, &modelgateway.CoolingError{
			Until: cooling.Until, Code: modelgateway.CoolingCode(cooling.Code), Reason: cooling.Reason,
			ListUnknown: cooling.ListUnknown,
		}
	case errors.Is(err, subscription.ErrNoAccount):
		return modelgateway.AccountToken{}, fmt.Errorf("%w: %w", modelgateway.ErrNoAccount, err)
	case errors.Is(err, subscription.ErrModelNotServed):
		return modelgateway.AccountToken{}, fmt.Errorf("%w: %w", modelgateway.ErrModelNotServed, err)
	case errors.Is(err, subscription.ErrNoModel):
		return modelgateway.AccountToken{}, fmt.Errorf("%w: %w", modelgateway.ErrNoModel, err)
	case err != nil:
		return modelgateway.AccountToken{}, err
	}

	return modelgateway.AccountToken{
		AccountID: t.AccountID, Runtime: t.Runtime, ExternalID: t.ExternalID, AccessToken: t.AccessToken, Project: t.Project,
		Plan: t.Plan, Version: t.Version, Verifying: t.Verifying,
		VerificationRetry: t.VerificationRetry, AppealURL: t.AppealURL,
	}, nil
}

// servedLimits and servedWires are what the subscriptions say of the models their vendors serve
// (subscription.Service).
type (
	servedLimits interface {
		ServedLimits(ctx context.Context, runtime, model string) (window, output int64, ok bool)
	}
	servedWires interface {
		ServedWire(ctx context.Context, runtime, model string) (wire string, ok bool)
	}
	servedFree interface {
		ServedFree(ctx context.Context, runtime, model string) bool
	}
	servedNames interface {
		ServedDisplayName(ctx context.Context, runtime, model string) (name string, ok bool)
	}
	// servedFreeLimits is what OpenCode's public list gives each free model (subscription.OpenCodeFree, issue #1764).
	servedFreeLimits interface {
		ServedLimits(ctx context.Context, model string) (window, output int64, ok bool)
	}
	// servedFreeNames is the full display name OpenCode's public list gives each free model (issue #2021).
	servedFreeNames interface {
		ServedDisplayName(ctx context.Context, model string) (name string, ok bool)
	}
)

// subscriptionsServed is what the subscriptions say of the models their vendors serve, for the gateway and the
// providers' lists (subscription.Service).
type subscriptionsServed interface {
	servedLimits
	servedNames
	ServedList(ctx context.Context, runtime string) ([]string, time.Time, bool)
}

// gatewayVendorModels makes the subscription providers' models (VendorModels), the window and largest output the
// gateway serves each model with, and the full display name each vendor gives its models, sharing one reader of
// OpenCode's free models: the hourly update reads its list, and the gateway answers a free model's limits and display
// name from what it read (issues #1706, #1764, #2021). freeBase is OpenCode's origin, empty for opencode.ai.
func gatewayVendorModels(
	subs subscriptionsServed, svc *orchestration.Service, logger *slog.Logger, freeBase string,
) (
	*subscription.VendorModels,
	func(ctx context.Context, kind, upstream string) (int64, int64, bool),
	func(ctx context.Context, kind, upstream string) (string, bool),
) {
	free := subscription.NewOpenCodeFree(freeBase)

	return subscription.NewVendorModels(subs, svc.Profiles(), logger).WithFreeModels(free.Models),
		gatewayServedLimits(subs, free),
		gatewayServedName(subs, free)
}

// gatewayServedLimits gives the gateway what an Antigravity account (issue #587), an OpenCode Go key (issue #854) or a
// Qoder PAT (issue #1752) is served each model with, waiting for a list being read no later than the request's one wait (listDeadline,
// issue #814), and what OpenCode's public list gives a free model (issue #1764), which no account is needed for; a nil
// free knows none.
func gatewayServedLimits(
	subs servedLimits, free servedFreeLimits,
) func(ctx context.Context, kind, upstream string) (int64, int64, bool) {
	return func(ctx context.Context, kind, upstream string) (int64, int64, bool) {
		switch kind {
		case profilestore.ProviderOpenCodeFree:
			if free == nil {
				return 0, 0, false
			}

			return free.ServedLimits(ctx, upstream)
		case profilestore.ProviderAntigravitySubscription, profilestore.ProviderOpenCodeGo,
			profilestore.ProviderQoder:
			runtime, _ := profilestore.SubscriptionRuntime(kind)

			return subs.ServedLimits(keyAccounts(listDeadline(ctx)), runtime, upstream)
		default:
			return 0, 0, false
		}
	}
}

// gatewayServedWire gives the gateway the wire OpenCode Go (issue #854) serves each model on, from its model list,
// waiting as gatewayServedLimits does.
func gatewayServedWire(subs servedWires) func(ctx context.Context, kind, upstream string) (string, bool) {
	return func(ctx context.Context, kind, upstream string) (string, bool) {
		if kind != profilestore.ProviderOpenCodeGo {
			return "", false
		}

		runtime, _ := profilestore.SubscriptionRuntime(kind)

		return subs.ServedWire(keyAccounts(listDeadline(ctx)), runtime, upstream)
	}
}

// gatewayServedName gives the gateway the full display name a vendor's list gives each model (Qoder's display_name,
// issue #1750; OpenCode Go and OpenCode Free's name, falling back to the embedded models.dev catalog when the live
// list has not been read or no account is usable, issue #2021), waiting as gatewayServedLimits does.
func gatewayServedName(
	subs servedNames, free servedFreeNames,
) func(ctx context.Context, kind, upstream string) (string, bool) {
	return func(ctx context.Context, kind, upstream string) (string, bool) {
		switch kind {
		case profilestore.ProviderOpenCodeFree:
			if free != nil {
				if name, ok := free.ServedDisplayName(ctx, upstream); ok {
					return name, true
				}
			}

			return prices.DisplayName(kind, upstream)
		case profilestore.ProviderQoder:
			if subs == nil {
				return "", false
			}

			runtime, _ := profilestore.SubscriptionRuntime(kind)

			return subs.ServedDisplayName(keyAccounts(listDeadline(ctx)), runtime, upstream)
		case profilestore.ProviderOpenCodeGo:
			if subs != nil {
				runtime, _ := profilestore.SubscriptionRuntime(kind)
				if name, ok := subs.ServedDisplayName(keyAccounts(listDeadline(ctx)), runtime, upstream); ok {
					return name, true
				}
			}

			return prices.DisplayName(kind, upstream)
		default:
			return "", false
		}
	}
}

// gatewayServedFree gives the gateway which models OpenCode Go gives free, as its model list prices them (issue
// #1424), waiting as gatewayServedLimits does.
func gatewayServedFree(subs servedFree) func(ctx context.Context, kind, upstream string) bool {
	return func(ctx context.Context, kind, upstream string) bool {
		if kind != profilestore.ProviderOpenCodeGo {
			return false
		}

		runtime, _ := profilestore.SubscriptionRuntime(kind)

		return subs.ServedFree(keyAccounts(listDeadline(ctx)), runtime, upstream)
	}
}

// gatewayProviderList lists every provider for the gateway, which serves each subscription's models (issue #549).
func gatewayProviderList(svc *orchestration.Service) func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
	return func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
		ps, err := svc.Profiles().ListProviders(ctx)
		if err != nil {
			return nil, err
		}

		out := make([]modelgateway.ProviderInfo, 0, len(ps))
		for _, p := range ps {
			out = append(out, modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef,
				APIType: p.APIType, CustomHeaders: p.CustomHeaders,
				Models: p.Models, Hidden: p.HiddenModels,
			})
		}

		return out, nil
	}
}

// gatewayProviders gives the gateway the providers orchestration keeps.
func gatewayProviders(svc *orchestration.Service) modelgateway.Providers {
	return func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
		p, err := svc.Profiles().GetProvider(ctx, name)
		if errors.Is(err, orchestration.ErrNotFound) {
			return modelgateway.ProviderInfo{}, fmt.Errorf("%w: provider %q", modelgateway.ErrNotFound, name)
		}

		if err != nil {
			return modelgateway.ProviderInfo{}, err
		}

		return modelgateway.ProviderInfo{
			Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef,
			APIType: p.APIType, CustomHeaders: p.CustomHeaders,
			Models: p.Models, Hidden: p.HiddenModels, Admits: func(model string) bool { return !p.BelowFloor(model) },
		}, nil
	}
}
