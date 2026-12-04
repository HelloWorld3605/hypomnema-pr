package subscription

import (
	"context"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// OpenRouter (issue #1216): an API key the owner pastes (`accounts add openrouter <label> --token -`, or the Models
// page), each key an account as an OpenCode Go key is, with no login and nothing to refresh: 9Router keeps one
// OpenRouter connection with its API key (open-sse/providers/registry/openrouter.js, authType apikey) and OmniRoute
// looks up the openrouter connection's key for its decisions (open-sse/config/systemOneRegistry.ts). The model
// gateway asks OpenRouter's decision models with it; it reads no model list and no limits (left out by issue #1216).

// OpenRouterRuntime is the runtime of an OpenRouter key's account (orchestration.OpenRouterRuntime).
const OpenRouterRuntime = "openrouter"

// OpenRouter is the Vendor for OpenRouter API keys.
type OpenRouter struct{}

// NewOpenRouter returns the Vendor for OpenRouter API keys.
func NewOpenRouter() *OpenRouter { return &OpenRouter{} }

// Runtime implements Vendor.
func (*OpenRouter) Runtime() string { return OpenRouterRuntime }

// RefreshLead implements Vendor: a key does not end.
func (*OpenRouter) RefreshLead() time.Duration { return 0 }

// RefreshSpacing implements Vendor.
func (*OpenRouter) RefreshSpacing() time.Duration { return 0 }

// Begin implements Vendor: the account is a key the owner pastes, never a login.
func (*OpenRouter) Begin(context.Context) (*Attempt, error) {
	return nil, fmt.Errorf("%w: an OpenRouter account is an API key; add it with `accounts add %s <label> --token -`",
		ErrUnknownVendor, OpenRouterRuntime)
}

// Refresh implements Vendor: a key has nothing to refresh.
func (*OpenRouter) Refresh(context.Context, vault.Payload) (vault.Refreshed, error) {
	return vault.Refreshed{}, fmt.Errorf("an OpenRouter key is not refreshed")
}

// Identify implements Vendor: a key names nobody.
func (*OpenRouter) Identify(context.Context, vault.Payload) (Identity, error) { return Identity{}, nil }
