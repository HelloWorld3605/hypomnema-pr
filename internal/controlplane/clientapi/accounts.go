package clientapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// The accounts and the gateway's models, for the Models page (issue #199).
// The references that keep subscription accounts show an account under its
// provider with its state: 9router (providers/[id]/ConnectionRow.js),
// OpenClaw (pages/model-providers), Orca (settings/accounts).

// ListAccounts returns the accounts workers and the gateway run under, with
// the state of each sign-in made on the control plane. No secret is in it.
func (s *Server) ListAccounts(ctx context.Context, _ openapi.ListAccountsRequestObject,
) (openapi.ListAccountsResponseObject, error) {
	accounts, err := s.listAccounts(ctx)
	if err != nil {
		return nil, err
	}

	bindings, err := s.svc.AllAccountEgress(ctx)
	if err != nil {
		return nil, err
	}

	out := openapi.ListAccounts200JSONResponse{Data: make([]openapi.Account, 0, len(accounts))}
	for _, a := range accounts {
		shown := toAccount(a)
		applyAccountEgress(&shown, a.ID, bindings)
		out.Data = append(out.Data, shown)
	}

	return out, nil
}

func (s *Server) listAccounts(ctx context.Context) ([]subscription.Account, error) {
	if s.accounts != nil {
		return s.accounts.List(ctx)
	}

	plain, err := s.svc.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]subscription.Account, 0, len(plain))
	for _, a := range plain {
		out = append(out, subscription.Account{Account: a})
	}

	return out, nil
}

// account returns one account as the API shows it.
func (s *Server) account(ctx context.Context, id string) (openapi.Account, error) {
	accounts, err := s.listAccounts(ctx)
	if err != nil {
		return openapi.Account{}, err
	}

	for _, a := range accounts {
		if a.ID == id {
			shown := toAccount(a)
			binding, err := s.svc.AccountEgress(ctx, id)
			if err != nil {
				return openapi.Account{}, err
			}

			setAccountEgress(&shown, binding)

			return shown, nil
		}
	}

	return openapi.Account{}, fmt.Errorf("%w: account %s", orchestration.ErrNotFound, id)
}

// EnableAccount puts an account back in use.
func (s *Server) EnableAccount(ctx context.Context, req openapi.EnableAccountRequestObject,
) (openapi.EnableAccountResponseObject, error) {
	if err := s.svc.EnableAccount(ctx, req.AccountId); err != nil {
		return nil, err
	}

	a, err := s.account(ctx, req.AccountId)
	if err != nil {
		return nil, err
	}

	return openapi.EnableAccount200JSONResponse(a), nil
}

// DisableAccount takes an account out of use: placement and the gateway pass
// it over, and its sign-in and its record stay (9router's active toggle).
func (s *Server) DisableAccount(ctx context.Context, req openapi.DisableAccountRequestObject,
) (openapi.DisableAccountResponseObject, error) {
	if err := s.svc.DisableAccount(ctx, req.AccountId); err != nil {
		return nil, err
	}

	a, err := s.account(ctx, req.AccountId)
	if err != nil {
		return nil, err
	}

	return openapi.DisableAccount200JSONResponse(a), nil
}

// RemoveAccount deletes an account that was signed in on the control plane,
// with its tokens. One whose CLI was signed in on a node has no tokens here
// and is refused: its login is on that node.
func (s *Server) RemoveAccount(ctx context.Context, req openapi.RemoveAccountRequestObject,
) (openapi.RemoveAccountResponseObject, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: accounts are not signed in on this control plane", orchestration.ErrUnavailable)
	}

	if err := s.accounts.Remove(ctx, req.AccountId); err != nil {
		if errors.Is(err, subscription.ErrNoTokens) {
			return nil, fmt.Errorf("%w: %w", orchestration.ErrConflict, err)
		}

		return nil, err
	}

	return openapi.RemoveAccount204Response{}, nil
}

// GetAccountLimits returns how much of an account's limits is used (issue
// #199, decisions 7 and 8). The reading and its cache are the subscription
// service's. An account with nothing to show is no error: the page shows the
// account without its bars, as 9router's and Orca's do, and says why. An
// earlier reading given for a failed call says why too (issue #1198).
func (s *Server) GetAccountLimits(ctx context.Context, req openapi.GetAccountLimitsRequestObject,
) (openapi.GetAccountLimitsResponseObject, error) {
	out := openapi.AccountLimits{Windows: []openapi.AccountLimitWindow{}}

	if s.accounts == nil {
		why := openapi.AccountLimitsUnavailableNotGiven
		out.Unavailable = &why

		return openapi.GetAccountLimits200JSONResponse(out), nil
	}

	limits, err := s.accounts.Limits(ctx, req.AccountId, val(req.Params.Fresh))
	if err != nil {
		if errors.Is(err, orchestration.ErrNotFound) {
			return nil, err
		}

		explainLimits(&out, err)

		return openapi.GetAccountLimits200JSONResponse(out), nil
	}

	return openapi.GetAccountLimits200JSONResponse(toLimits(limits)), nil
}

// RedeemAccountLimitReset uses one of an account's limit resets (issue #199,
// decision 17). It cannot be taken back, so the page asks first; the request
// id is the page's, and a request sent twice uses one reset.
func (s *Server) RedeemAccountLimitReset(ctx context.Context, req openapi.RedeemAccountLimitResetRequestObject,
) (openapi.RedeemAccountLimitResetResponseObject, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: accounts are not signed in on this control plane", orchestration.ErrUnavailable)
	}

	limits, err := s.accounts.UseReset(ctx, req.AccountId, req.Body.RequestId, val(req.Body.GrantId))

	switch {
	case err == nil:
		return openapi.RedeemAccountLimitReset200JSONResponse(toLimits(limits)), nil
	case errors.Is(err, orchestration.ErrNotFound):
		return nil, err
	case errors.Is(err, subscription.ErrBadResetRequest):
		return nil, fmt.Errorf("%w: %w", orchestration.ErrInvalid, err)
	case errors.Is(err, subscription.ErrNoResets), errors.Is(err, subscription.ErrNothingToReset),
		errors.Is(err, subscription.ErrUnknownReset), errors.Is(err, subscription.ErrNoResetClears),
		errors.Is(err, subscription.ErrResetWait), errors.Is(err, subscription.ErrNoTokens),
		errors.Is(err, subscription.ErrNoLimits), errors.Is(err, subscription.ErrWorkspaceDeactivated):
		return nil, fmt.Errorf("%w: %w", orchestration.ErrConflict, err)
	default:
		return nil, fmt.Errorf("%w: %w", orchestration.ErrUnavailable, err)
	}
}

// CheckAccountWorkspace is "Check again" on an account of a deactivated workspace (issue #1414): one limits call,
// its answer shown, no account turned on. The owner turns the accounts on himself (EnableAccount), as the workspace
// may come back on terms that rule out its earlier use (inferred, the issue's row 4).
func (s *Server) CheckAccountWorkspace(ctx context.Context, req openapi.CheckAccountWorkspaceRequestObject,
) (openapi.CheckAccountWorkspaceResponseObject, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: accounts are not signed in on this control plane", orchestration.ErrUnavailable)
	}

	limits, err := s.accounts.CheckWorkspace(ctx, req.AccountId)
	if err != nil {
		if errors.Is(err, orchestration.ErrNotFound) {
			return nil, err
		}

		out := openapi.AccountLimits{Windows: []openapi.AccountLimitWindow{}}
		explainLimits(&out, err)

		return openapi.CheckAccountWorkspace200JSONResponse(out), nil
	}

	return openapi.CheckAccountWorkspace200JSONResponse(toLimits(limits)), nil
}

// EndAccountUsageLimit puts an account that rests on a used-up limit back in use now, when its quota came back
// another way than a reset used here (issue #1438). The subscription service reads its limits again first; a
// reading that does not show the quota back, or a limit met meanwhile, changes nothing and is 409 with why.
func (s *Server) EndAccountUsageLimit(ctx context.Context, req openapi.EndAccountUsageLimitRequestObject,
) (openapi.EndAccountUsageLimitResponseObject, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: accounts are not signed in on this control plane", orchestration.ErrUnavailable)
	}

	_, err := s.accounts.EndUsageLimit(ctx, req.AccountId)

	switch {
	case err == nil:
	case errors.Is(err, orchestration.ErrNotFound), errors.Is(err, orchestration.ErrConflict):
		return nil, err
	case errors.Is(err, subscription.ErrNotResting), errors.Is(err, subscription.ErrQuotaNotBack),
		errors.Is(err, subscription.ErrNoLimits), errors.Is(err, subscription.ErrNoTokens),
		errors.Is(err, subscription.ErrWorkspaceDeactivated):
		return nil, fmt.Errorf("%w: %w", orchestration.ErrConflict, err)
	default:
		return nil, fmt.Errorf("%w: %w", orchestration.ErrUnavailable, err)
	}

	a, err := s.account(ctx, req.AccountId)
	if err != nil {
		return nil, err
	}

	return openapi.EndAccountUsageLimit200JSONResponse(a), nil
}

// toLimits is a reading as the API shows it.
func toLimits(limits subscription.Limits) openapi.AccountLimits {
	out := openapi.AccountLimits{Windows: []openapi.AccountLimitWindow{}}

	for _, w := range limits.Windows {
		window := openapi.AccountLimitWindow{Name: w.Name, UsedPercent: float32(w.UsedPercent)}
		if w.ResetsAt.After(time.Unix(0, 0)) {
			window.ResetsAt = &w.ResetsAt
		}

		out.Windows = append(out.Windows, window)
	}

	if !limits.ReadAt.IsZero() {
		out.ReadAt = &limits.ReadAt
	}

	if limits.Resets.Available > 0 {
		resets := openapi.AccountLimitResets{Available: limits.Resets.Available}
		if !limits.Resets.ExpiresAt.IsZero() {
			resets.ExpiresAt = &limits.Resets.ExpiresAt
		}

		resets.Grants = toResetGrants(limits.Resets.Grants)
		out.Resets = &resets
	}

	if limits.Stale != nil {
		explainLimits(&out, limits.Stale)
	}

	return out
}

// explainLimits says why a reading has no windows, or why its windows are an
// earlier reading: the kind, the server's words and, for a rest, when the
// vendor is asked again (CLIProxyAPI's status_message and next_retry).
func explainLimits(out *openapi.AccountLimits, err error) {
	why, detail := limitsUnavailable(err)
	out.Unavailable = &why

	if detail != "" {
		out.Detail = &detail
	}

	if resting := (*subscription.LimitsRestingError)(nil); errors.As(err, &resting) {
		out.RetryAt = &resting.Until
	}

	if verify := (*subscription.VerificationError)(nil); errors.As(err, &verify) && verify.URL != "" {
		out.VerificationUrl = &verify.URL
	}
}

// limitsUnavailable says why an account has no limits to show, or no fresh ones.
func limitsUnavailable(err error) (openapi.AccountLimitsUnavailable, string) {
	switch {
	case errors.Is(err, subscription.ErrNoLimits):
		return openapi.AccountLimitsUnavailableNotGiven, ""
	case errors.Is(err, subscription.ErrWorkspaceDeactivated):
		return openapi.AccountLimitsUnavailableWorkspaceDeactivated, ""
	case errors.Is(err, subscription.ErrNoTokens):
		return openapi.AccountLimitsUnavailableSignIn, ""
	case errors.Is(err, subscription.ErrLimitsResting):
		return openapi.AccountLimitsUnavailableResting, ""
	case errors.Is(err, subscription.ErrLimitsRefused):
		return openapi.AccountLimitsUnavailableRefused, err.Error()
	case errors.As(err, new(*subscription.VerificationError)):
		return openapi.AccountLimitsUnavailableVerification, err.Error()
	default:
		return openapi.AccountLimitsUnavailableFailed, err.Error()
	}
}

// ListGatewayModels returns the models the gateway serves, where each is
// served from, in the order its targets are tried, and its attributes.
func (s *Server) ListGatewayModels(ctx context.Context, _ openapi.ListGatewayModelsRequestObject,
) (openapi.ListGatewayModelsResponseObject, error) {
	out := openapi.ListGatewayModels200JSONResponse{Data: []openapi.GatewayModel{}}
	if s.gatewayModels == nil {
		return out, nil
	}

	models, err := s.gatewayModels.ListModels(ctx)
	if err != nil {
		return nil, err
	}

	// Each model's attributes may read what its accounts are served: they read the accounts once for the whole list
	// (issue #1582).
	ctx = subscription.WithAccountsRead(ctx)

	resolved, err := s.gatewayModels.ResolveAll(ctx, models)
	if err != nil {
		return nil, err
	}

	for i, m := range models {
		out.Data = append(out.Data, toGatewayModel(m, resolved[i]))
	}

	return out, nil
}

// ApplyGatewayModel creates or replaces a gateway-table model (alias or fallback chain); only the owner.
func (s *Server) ApplyGatewayModel(ctx context.Context, req openapi.ApplyGatewayModelRequestObject,
) (openapi.ApplyGatewayModelResponseObject, error) {
	if s.gatewayModels == nil {
		return nil, fmt.Errorf("%w: this control plane runs no model gateway", orchestration.ErrUnavailable)
	}

	b := req.Body
	targets := make([]modelgateway.Target, 0, len(b.Targets))
	for _, t := range b.Targets {
		targets = append(targets, modelgateway.Target{
			Provider: t.Provider, UpstreamModel: t.UpstreamModel,
		})
	}

	var attrs modelgateway.Attributes
	if a := b.Attributes; a != nil {
		attrs = modelgateway.Attributes{
			ContextWindow: a.ContextWindow, MaxOutput: a.MaxOutput, Reasoning: a.Reasoning,
			Input: words(val(a.Input)), Efforts: words(val(a.Efforts)),
		}
	}

	m, err := s.gatewayModels.ApplyModelSpec(ctx, req.Model, targets, attrs)
	if err != nil {
		return nil, gatewayKeyError(err)
	}

	resolved, err := s.gatewayModels.Resolve(ctx, m)
	if err != nil {
		return nil, err
	}

	return openapi.ApplyGatewayModel200JSONResponse(toGatewayModel(m, resolved)), nil
}

// DeleteGatewayModel removes a gateway-table model; only the owner.
func (s *Server) DeleteGatewayModel(ctx context.Context, req openapi.DeleteGatewayModelRequestObject,
) (openapi.DeleteGatewayModelResponseObject, error) {
	if s.gatewayModels == nil {
		return nil, fmt.Errorf("%w: this control plane runs no model gateway", orchestration.ErrUnavailable)
	}

	if err := s.gatewayModels.DeleteModel(ctx, req.Model); err != nil {
		return nil, gatewayKeyError(err)
	}

	return openapi.DeleteGatewayModel204Response{}, nil
}

// SetGatewayModelAttributes sets the attributes a gateway model's YAML holds
// (issue #367); one left out comes from models.dev again.
func (s *Server) SetGatewayModelAttributes(ctx context.Context, req openapi.SetGatewayModelAttributesRequestObject,
) (openapi.SetGatewayModelAttributesResponseObject, error) {
	if s.gatewayModels == nil {
		return nil, fmt.Errorf("%w: this control plane runs no model gateway", orchestration.ErrUnavailable)
	}

	b := req.Body
	m, err := s.gatewayModels.SetAttributes(ctx, req.Model, modelgateway.Attributes{
		ContextWindow: b.ContextWindow, MaxOutput: b.MaxOutput, Reasoning: b.Reasoning,
		Input: words(val(b.Input)), Efforts: words(val(b.Efforts)),
	})
	if err != nil {
		return nil, gatewayKeyError(err)
	}

	resolved, err := s.gatewayModels.Resolve(ctx, m)
	if err != nil {
		return nil, err
	}

	return openapi.SetGatewayModelAttributes200JSONResponse(toGatewayModel(m, resolved)), nil
}

func toGatewayModel(m modelgateway.Model, r modelgateway.Resolved) openapi.GatewayModel {
	inTable := m.Source != ""
	out := openapi.GatewayModel{
		Name: m.Name, UpdatedAt: m.UpdatedAt, Targets: []openapi.GatewayModelTarget{}, Hidden: m.Hidden,
		InTable: &inTable,
		Attributes: openapi.GatewayModelAttributes{
			ContextWindow: openapi.GatewayModelTokens{
				Value: r.ContextWindow.Value, Source: openapi.GatewayModelSource(r.ContextWindow.Source),
				ModelsDev: r.ContextWindow.ModelsDev,
			},
			MaxOutput: openapi.GatewayModelTokens{
				Value: r.MaxOutput.Value, Source: openapi.GatewayModelSource(r.MaxOutput.Source),
				ModelsDev: r.MaxOutput.ModelsDev,
			},
			Input: openapi.GatewayModelInput{
				Value: kinds[openapi.GatewayModelInputKind](r.Input.Value), Source: openapi.GatewayModelSource(r.Input.Source),
				ModelsDev: kinds[openapi.GatewayModelInputKind](r.Input.ModelsDev),
			},
			Reasoning: openapi.GatewayModelReasoning{
				Value: r.Reasoning.Value, Source: openapi.GatewayModelSource(r.Reasoning.Source),
				ModelsDev: r.Reasoning.ModelsDev,
			},
			Efforts: openapi.GatewayModelEfforts{
				Value: kinds[openapi.GatewayModelEffort](r.Efforts.Value), Source: openapi.GatewayModelSource(r.Efforts.Source),
				ModelsDev: kinds[openapi.GatewayModelEffort](r.Efforts.ModelsDev),
			},
		},
	}

	if r.VendorName != "" {
		out.DisplayName = &r.VendorName
	}

	if p := r.Price; p != nil {
		out.Attributes.Price = &openapi.GatewayModelPrice{
			Input: dollars(p.Input), Output: dollars(p.Output), CacheRead: dollarsOrNil(p.CacheRead),
			CacheWrite: dollarsOrNil(p.CacheWrite),
		}
	}

	for _, t := range m.Targets {
		out.Targets = append(out.Targets, openapi.GatewayModelTarget{
			Provider: t.Provider, UpstreamModel: t.UpstreamModel,
		})
	}

	return out
}

// kinds is a list of words as the API's enum, nil when there is none.
func kinds[T ~string](l *[]string) *[]T {
	if l == nil {
		return nil
	}

	out := make([]T, 0, len(*l))
	for _, w := range *l {
		out = append(out, T(w))
	}

	return &out
}

// words is a list of the API's enum as words.
func words[T ~string](l []T) []string {
	out := make([]string, 0, len(l))
	for _, w := range l {
		out = append(out, string(w))
	}

	return out
}

// dollars is a price in micro-dollars per million tokens as dollars.
func dollars(micros *int64) float64 { return float64(val(micros)) / 1_000_000 }

func dollarsOrNil(micros *int64) *float64 {
	if micros == nil {
		return nil
	}

	d := dollars(micros)

	return &d
}

func toAccount(a subscription.Account) openapi.Account {
	out := openapi.Account{
		Id: a.ID, Runtime: a.Runtime, Label: a.Label, Status: openapi.AccountStatus(a.Status),
		Position: a.Position, CoolingUntil: a.CoolingUntil, TokenExpiresAt: a.AccessTokenExpiresAt,
		CreatedAt: a.CreatedAt,
	}

	if a.CoolingUntil != nil {
		// Why it rests, in one closed set (issue #1305); unknown for a cooldown that names none.
		code := openapi.CoolingCode(a.CoolingCode)
		if !code.Valid() {
			code = openapi.CoolingUnknown
		}

		out.CoolingCode = &code
	}

	if a.CoolingUntil != nil && a.CoolingReason != "" {
		out.CoolingReason = &a.CoolingReason
	}

	// Google's link to appeal an account it suspended for its terms (issue #1841), never a log line.
	if a.AppealURL != "" {
		out.AppealUrl = &a.AppealURL
	}

	// Taken out of use for a cause only the owner ends (issues #1414, #1763).
	if code := openapi.AccountOffCode(a.OffCode); code.Valid() {
		out.OffCode, out.OffAt = &code, a.OffAt
		if a.OffReason != "" {
			out.OffReason = &a.OffReason
		}
	}

	// A Codex account's ChatGPT workspace, which its accounts share (issue #1414).
	if a.Runtime == "codex" && a.ExternalID != "" {
		out.Workspace = &a.ExternalID
	}

	if a.Email != "" {
		out.Email = &a.Email
	}

	if a.Plan != "" {
		out.Plan = &a.Plan
	}

	if v := a.Verification; v != nil {
		out.Verification = &openapi.AccountVerification{AskedAt: v.AskedAt, NextTryAt: v.RetryAt}
		if v.URL != "" {
			out.Verification.Url = &v.URL
		}

		if v.Message != "" {
			out.Verification.Message = &v.Message
		}
	}

	signIns := map[subscription.State]openapi.AccountSignIn{
		subscription.StateActive:        openapi.AccountSignInActive,
		subscription.StateLoginRequired: openapi.AccountSignInLoginRequired,
		subscription.StateNoTokens:      openapi.AccountSignInNoTokens,
	}
	if signIn, ok := signIns[a.State]; ok {
		out.SignIn = &signIn
	}

	return out
}

// toResetGrants are an account's resets one by one as the API shows them (issue #841).
func toResetGrants(grants []subscription.ResetGrant) []openapi.AccountLimitResetGrant {
	out := make([]openapi.AccountLimitResetGrant, 0, len(grants))

	for _, g := range grants {
		grant := openapi.AccountLimitResetGrant{Id: g.ID, Available: g.Available, Clears: g.Clears}
		if grant.Clears == nil {
			grant.Clears = []string{}
		}

		if g.Label != "" {
			grant.Label = &g.Label
		}

		if !g.ExpiresAt.IsZero() {
			grant.ExpiresAt = &g.ExpiresAt
		}

		out = append(out, grant)
	}

	return out
}
