package clientapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// Settings → Decisions (issue #1751): the decision models of POST /v1/systemone in the order a request without a
// model asks them, each with its provider, state and usage, as the Images page lists its providers (images.go); the
// order the owner sets, here or with `hypomnema decisions order`; and the page's example decision, which the owner
// asks with his session as 9Router's example card sends its request (GenericExampleCard.js handleRun).

// Decisions is what the Decisions page shows and changes: the model gateway's decision order and models.
type Decisions interface {
	DecisionModels(ctx context.Context) ([]modelgateway.DecisionModel, error)
	DecisionCounts(ctx context.Context, now time.Time, models []string) (map[string]modelgateway.DecisionCount, error)
	SetDecisionOrder(ctx context.Context, models []string) error
	Decide(ctx context.Context, raw []byte) (modelgateway.DecisionAnswer, error)
}

// WithDecisions gives the API the gateway's decision models.
func (s *Server) WithDecisions(decisions Decisions) *Server {
	s.decisions = decisions

	return s
}

var errNoDecisions = fmt.Errorf("%w: this control plane asks no decisions", orchestration.ErrUnavailable)

// GetDecisions answers the decision models.
func (s *Server) GetDecisions(ctx context.Context, _ openapi.GetDecisionsRequestObject,
) (openapi.GetDecisionsResponseObject, error) {
	out, err := s.decisionModels(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.GetDecisions200JSONResponse(out), nil
}

// SetDecisionOrder keeps the decision order and answers the models in it.
func (s *Server) SetDecisionOrder(ctx context.Context, req openapi.SetDecisionOrderRequestObject,
) (openapi.SetDecisionOrderResponseObject, error) {
	if s.decisions == nil {
		return nil, errNoDecisions
	}

	if err := s.decisions.SetDecisionOrder(ctx, req.Body.Models); err != nil {
		return nil, gatewayKeyError(err)
	}

	out, err := s.decisionModels(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetDecisionOrder200JSONResponse(out), nil
}

// TryDecision asks the page's example decision as the gateway asks one, and answers the model's answer; a refusal is
// an error with the provider's words.
func (s *Server) TryDecision(ctx context.Context, req openapi.TryDecisionRequestObject,
) (openapi.TryDecisionResponseObject, error) {
	if s.decisions == nil {
		return nil, errNoDecisions
	}

	raw, err := json.Marshal(req.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: the decision cannot be read: %w", orchestration.ErrInvalid, err)
	}

	answer, err := s.decisions.Decide(ctx, raw)
	if err != nil {
		return nil, err
	}

	if answer.Status != http.StatusOK {
		return nil, refusedDecision(answer)
	}

	var out openapi.DecisionAnswer
	if err := json.Unmarshal(answer.Body, &out); err != nil {
		return nil, fmt.Errorf("reading the decision's answer: %w", err)
	}

	return openapi.TryDecision200JSONResponse(out), nil
}

// decisionModels are the decision models with their state: one of OpenRouter can decide with an OpenRouter key in
// use as an account (Status active, signed in), as the gateway takes them (subscription.Service.Token); a keyless one
// needs none. It rests while each such account rests, its own rest on the account counted, or, keyless, while it
// rests itself.
func (s *Server) decisionModels(ctx context.Context) (openapi.Decisions, error) {
	if s.decisions == nil {
		return openapi.Decisions{}, errNoDecisions
	}

	models, err := s.decisions.DecisionModels(ctx)
	if err != nil {
		return openapi.Decisions{}, err
	}

	names := make([]string, 0, len(models))
	for _, m := range models {
		names = append(names, m.Name)
	}

	now := s.now()

	counts, err := s.decisions.DecisionCounts(ctx, now, names)
	if err != nil {
		return openapi.Decisions{}, err
	}

	accounts, err := s.listAccounts(ctx)
	if err != nil {
		return openapi.Decisions{}, err
	}

	usable := map[string]int{}

	for _, a := range accounts {
		if a.Status == orchestration.AccountActive && a.State == subscription.StateActive {
			usable[a.Runtime]++
		}
	}

	out := openapi.Decisions{Models: make([]openapi.DecisionModelLink, 0, len(models))}

	for _, m := range models {
		c := counts[m.Name]
		link := openapi.DecisionModelLink{
			Model: m.Name, ModelName: ptr(m.FullName), Provider: m.Provider, ProviderKind: ptr(m.ProviderKind),
			ProviderName: ptr(m.ProviderName), Free: m.Free,
			Usage: openapi.WebSearchUsage{
				Today: openapi.WebSearchTally{Answered: c.Today.Answered, Failed: c.Today.Failed},
				Month: openapi.WebSearchTally{Answered: c.Month.Answered, Failed: c.Month.Failed},
			},
		}

		if c.Month.CostMicros > 0 {
			link.Usage.MonthDollars = ptr(float32(float64(c.Month.CostMicros) / 1e6))
		}

		if !m.Keyless && m.Unavailable == "" {
			n := usable[m.Runtime]
			link.Accounts = &n
		}

		switch {
		case m.Unavailable != "":
			link.State, link.UnavailableReason = openapi.DecisionModelLinkStateUnavailable, &m.Unavailable
		case !m.Keyless && usable[m.Runtime] == 0:
			link.State = openapi.DecisionModelLinkStateNotSetUp
		case m.Rest.Until.After(now):
			link.State, link.RestingUntil = openapi.DecisionModelLinkStateResting, timePtr(m.Rest.Until)

			if code := openapi.CoolingCode(m.Rest.Code); code.Valid() {
				link.CoolingCode = &code
			}

			link.CoolingReason = ptr(m.Rest.Reason)
		default:
			link.State = openapi.DecisionModelLinkStateReady
		}

		out.Models = append(out.Models, link)
	}

	return out, nil
}

// decisionRefusal is a decision the gateway refused, or every model of the order refused, with its status and the
// provider's words.
type decisionRefusal struct {
	status     int
	message    string
	retryAfter string
}

func (e *decisionRefusal) Error() string { return e.message }

// refusedDecision is the refusal of a decision answered with an error: OpenAI's error shape, the gateway's own, or
// another provider's message, else its status.
func refusedDecision(answer modelgateway.DecisionAnswer) error {
	var body struct {
		Error json.RawMessage `json:"error"`
	}

	message := ""

	if json.Unmarshal(answer.Body, &body) == nil {
		var e struct {
			Message string `json:"message"`
		}

		if json.Unmarshal(body.Error, &e) == nil {
			message = e.Message
		} else {
			_ = json.Unmarshal(body.Error, &message)
		}
	}

	if message == "" {
		message = fmt.Sprintf("the decision was refused (%d %s)", answer.Status, http.StatusText(answer.Status))
	}

	return &decisionRefusal{status: answer.Status, message: message, retryAfter: answer.RetryAfter}
}

// decisionCode is the code of a refused decision: a limit is rate limited, a refusal of the request the caller's to
// fix, anything else unavailable; ok is false for any other error.
func decisionCode(err error) (openapi.ErrorCode, bool) {
	var refused *decisionRefusal
	if !errors.As(err, &refused) {
		return "", false
	}

	switch status := refused.status; {
	case status == http.StatusTooManyRequests:
		return openapi.RateLimited, true
	case status >= 400 && status < 500:
		return openapi.InvalidRequest, true
	default:
		return openapi.Unavailable, true
	}
}

// decisionWait is the Retry-After of a refused decision that named one.
func decisionWait(err error) (string, bool) {
	var refused *decisionRefusal
	if !errors.As(err, &refused) || refused.retryAfter == "" {
		return "", false
	}

	return refused.retryAfter, true
}
