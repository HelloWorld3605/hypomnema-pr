package clientapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// GatewayBreakers is what the Models page reads and resets on the model gateway's per-model circuit breakers.
// Learned from 9router-go's ModelBreakerView.svelte: inspect tripped (provider, model) pairs and reset one or all.
type GatewayBreakers interface {
	ListModelBreakers() []modelgateway.ModelBreakerStatus
	ResetModelBreaker(provider, model string) bool
	ResetAllModelBreakers() int
}

// WithGatewayBreakers lets the owner inspect and reset the gateway's per-model circuit breakers.
func (s *Server) WithGatewayBreakers(b GatewayBreakers) *Server {
	s.gatewayBreakers = b

	return s
}

// ListGatewayBreakers answers the currently tripped or half-open model circuit breakers.
func (s *Server) ListGatewayBreakers(_ context.Context, _ openapi.ListGatewayBreakersRequestObject,
) (openapi.ListGatewayBreakersResponseObject, error) {
	if s.gatewayBreakers == nil {
		return nil, fmt.Errorf("%w: this control plane runs no model gateway", orchestration.ErrUnavailable)
	}

	return openapi.ListGatewayBreakers200JSONResponse{
		Data: toGatewayBreakers(s.gatewayBreakers.ListModelBreakers()),
	}, nil
}

// ResetGatewayBreakers resets one (provider, model) circuit breaker, or all of them when omitted.
func (s *Server) ResetGatewayBreakers(_ context.Context, req openapi.ResetGatewayBreakersRequestObject,
) (openapi.ResetGatewayBreakersResponseObject, error) {
	if s.gatewayBreakers == nil {
		return nil, fmt.Errorf("%w: this control plane runs no model gateway", orchestration.ErrUnavailable)
	}

	var provider, model string
	if req.Body != nil {
		provider = strings.TrimSpace(val(req.Body.Provider))
		model = strings.TrimSpace(val(req.Body.Model))
	}

	if (provider == "") != (model == "") {
		return nil, fmt.Errorf(
			"%w: provider and model must both be set, or both omitted to reset all breakers",
			orchestration.ErrInvalid,
		)
	}

	resetCount := 0
	if provider == "" {
		resetCount = s.gatewayBreakers.ResetAllModelBreakers()
	} else if s.gatewayBreakers.ResetModelBreaker(provider, model) {
		resetCount = 1
	}

	return openapi.ResetGatewayBreakers200JSONResponse{
		ResetCount: resetCount,
		Data:       toGatewayBreakers(s.gatewayBreakers.ListModelBreakers()),
	}, nil
}

func toGatewayBreakers(items []modelgateway.ModelBreakerStatus) []openapi.GatewayBreaker {
	out := make([]openapi.GatewayBreaker, 0, len(items))
	for _, b := range items {
		retryAfterSeconds := 0
		if b.RetryAfter > 0 {
			retryAfterSeconds = max(1, int((b.RetryAfter+time.Second-time.Nanosecond)/time.Second))
		}

		item := openapi.GatewayBreaker{
			Provider:          b.Provider,
			Model:             b.Model,
			State:             openapi.GatewayBreakerState(b.State),
			Failures:          b.Failures,
			Cycles:            b.Cycles,
			RetryAfterSeconds: retryAfterSeconds,
		}
		if !b.CooldownUntil.IsZero() {
			item.CooldownUntil = ptr(b.CooldownUntil)
		}
		if !b.LastFailure.IsZero() {
			item.LastFailureAt = ptr(b.LastFailure)
		}
		if b.LastError != "" {
			item.LastError = ptr(b.LastError)
		}

		out = append(out, item)
	}

	return out
}
