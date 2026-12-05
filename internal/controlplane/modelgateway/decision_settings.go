package modelgateway

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
)

// What the owner sets and sees on Settings → Decisions (issue #1751), as Settings → Images keeps its providers'
// order (image_settings.go): the order a decision request that names no model asks the decision models in, read at
// each request so a change counts from the next; each model's state and usage; and a decision the owner asks from
// the page's example card, as 9Router's example card sends its request (GenericExampleCard.js handleRun).

// DecisionOrder is the order a decision request that names no model asks the decision models in: the owner's,
// else the default (decisionOrder).
func (s *Service) DecisionOrder(ctx context.Context) ([]string, error) {
	order, err := s.read().ListGatewayDecisionModels(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the decision order: %w", err)
	}

	if len(order) == 0 {
		return append([]string(nil), decisionOrder...), nil
	}

	return order, nil
}

// maxDecisionOrder bounds the order: more models than a request would ever wait for.
const maxDecisionOrder = 20

// SetDecisionOrder keeps the order the decision models are asked in: at least one, each once, each a model of the
// gateway's decision catalog (decisionTargetOf); a model of no decision provider is refused, as a request naming it
// is.
func (s *Service) SetDecisionOrder(ctx context.Context, models []string) error {
	if len(models) == 0 || len(models) > maxDecisionOrder {
		return fmt.Errorf("%w: the order names 1 to %d decision models", ErrInvalid, maxDecisionOrder)
	}

	seen := map[string]bool{}

	for _, m := range models {
		if seen[m] {
			return fmt.Errorf("%w: the order names %s twice", ErrInvalid, m)
		}

		seen[m] = true

		if _, err := s.decisionTargetOf(ctx, m); err != nil {
			return err
		}
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.ClearGatewayDecisionModels(ctx); err != nil {
			return fmt.Errorf("clearing the decision order: %w", err)
		}

		for i, m := range models {
			if err := q.AddGatewayDecisionModel(ctx, store.AddGatewayDecisionModelParams{
				Model: m, Position: int64(i + 1), Now: now,
			}); err != nil {
				return fmt.Errorf("placing decision model %s: %w", m, err)
			}
		}

		return nil
	})
}

// DecisionTally is how many decisions a model answered and failed, and what its answers cost in micro-dollars, as
// each answer's usage said.
type DecisionTally struct {
	Answered, Failed int
	CostMicros       int64
}

// DecisionCount is a decision model's requests of the UTC day and month.
type DecisionCount struct {
	Today, Month DecisionTally
}

// DecisionCounts are each of models' decisions of the UTC day and month now is in, from the usage rows (a decision
// is one, named by its model, issue #1216).
func (s *Service) DecisionCounts(
	ctx context.Context, now time.Time, models []string,
) (map[string]DecisionCount, error) {
	out := map[string]DecisionCount{}
	if len(models) == 0 {
		return out, nil
	}

	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading the decision counts: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	q := store.New(tx)
	month := monthStart(now)
	day := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)

	for _, period := range []struct {
		since time.Time
		set   func(c *DecisionCount, t DecisionTally)
	}{
		{month, func(c *DecisionCount, t DecisionTally) { c.Month = t }},
		{day, func(c *DecisionCount, t DecisionTally) { c.Today = t }},
	} {
		rows, err := q.CountGatewayDecisionCalls(ctx, store.CountGatewayDecisionCallsParams{
			Since: period.since.UnixMilli(), Models: models,
		})
		if err != nil {
			return nil, fmt.Errorf("counting the decisions: %w", err)
		}

		for _, r := range rows {
			c := out[r.Model]
			period.set(&c, DecisionTally{Answered: int(r.Answered), Failed: int(r.Failed), CostMicros: r.CostMicros})
			out[r.Model] = c
		}
	}

	return out, nil
}

// DecisionModel is one model of the decision order, for the Decisions page.
type DecisionModel struct {
	// Name is "<provider>/<model>", as a request names it and its usage is recorded.
	Name string
	// FullName is the model's own full name; empty for a model that cannot be asked.
	FullName string
	// Provider is the provider's name, ProviderKind its kind and ProviderName what it is called.
	Provider, ProviderKind, ProviderName string
	// Keyless says it is asked with no account; else it is asked under the accounts of Runtime.
	Keyless bool
	Runtime string
	// Free says it costs nothing: a keyless model, or an OpenRouter model given free (freeModelSuffix).
	Free bool
	// Rest is until when it rests, and why: a keyless model's own rest, else when the first account of its runtime
	// that may ask it is free again, its own rest on that account counted; zero when one may ask it now.
	Rest Rest
	// Unavailable says why it cannot be asked (its provider is gone, or is of another kind); empty when it can.
	Unavailable string
}

// DecisionModels are the models of the decision order, in it, each with where it is asked and whether it rests now.
func (s *Server) DecisionModels(ctx context.Context) ([]DecisionModel, error) {
	order, err := s.svc.DecisionOrder(ctx)
	if err != nil {
		return nil, err
	}

	now := s.svc.clock.Now()
	out := make([]DecisionModel, 0, len(order))

	for _, name := range order {
		provider, _, _ := strings.Cut(name, "/")

		target, err := s.svc.decisionTargetOf(ctx, name)
		if err != nil {
			out = append(out, DecisionModel{
				Name: name, Provider: provider, Unavailable: strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "),
			})

			continue
		}

		m := DecisionModel{
			Name: name, FullName: target.fullName, Provider: provider, ProviderKind: target.kind,
			ProviderName: target.p.name, Keyless: target.p.keyless, Runtime: target.p.runtime,
			Free: target.p.keyless || strings.HasSuffix(target.upstream, freeModelSuffix),
		}

		switch {
		case target.p.keyless:
			m.Rest = s.freeRests.of(target.upstream, now)
		case s.accounts != nil:
			var modelReset func(string) Rest
			switch {
			case m.Free:
				modelReset = func(account string) Rest { return s.accountState.modelRest(account, name, now) }
			case target.p.runtime == antigravityRuntime:
				modelReset = func(account string) Rest { return s.antigravity.modelReset(account, target.upstream, now) }
			}

			if m.Rest, err = s.accounts.FirstFree(ctx, target.p.runtime, modelReset); err != nil {
				return nil, fmt.Errorf("reading when %s is free: %w", name, err)
			}
		}

		out = append(out, m)
	}

	return out, nil
}

// decisionsKeyName names the key the owner's own decisions, from the Decisions page, are recorded on.
const decisionsKeyName = "decisions"

// DecisionAnswer is what a decision asked from the Decisions page ended with, as POST /v1/systemone answers it: its
// status, its body (System One's answer, or the refusal) and its Retry-After.
type DecisionAnswer struct {
	Status     int
	Body       []byte
	RetryAfter string
}

// Decide asks a decision for the owner, from the Decisions page's example card (issue #1751): as POST /v1/systemone
// asks it, recorded on the key named decisions, made the first time as the meetings' is (MeetingsKey), since each
// decision is one usage row (issue #1216). The request is the owner's own, never sent before he asks.
func (s *Server) Decide(ctx context.Context, raw []byte) (DecisionAnswer, error) {
	id, err := s.svc.ownerKey(ctx, decisionsKeyName, EndpointDecisions)
	if err != nil {
		return DecisionAnswer{}, fmt.Errorf("making the decisions' gateway key: %w", err)
	}

	k, err := s.svc.getKey(ctx, id)
	if err != nil {
		return DecisionAnswer{}, err
	}

	r, err := http.NewRequestWithContext(ctx, http.MethodPost, systemOnePath, bytes.NewReader(raw))
	if err != nil {
		return DecisionAnswer{}, fmt.Errorf("building the decision: %w", err)
	}

	w := &answerBuffer{header: http.Header{}}
	s.serveDecision(w, r, k, raw, s.svc.clock.Now())

	if w.status == 0 {
		if err := ctx.Err(); err != nil {
			return DecisionAnswer{}, err
		}

		w.status = http.StatusOK
	}

	return DecisionAnswer{Status: w.status, Body: w.body.Bytes(), RetryAfter: w.header.Get("Retry-After")}, nil
}

// answerBuffer is an http.ResponseWriter that keeps what is answered, for a request the gateway serves in-process.
type answerBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *answerBuffer) Header() http.Header { return b.header }

func (b *answerBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *answerBuffer) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)

	n, err := b.body.Write(p)
	if err != nil {
		return n, fmt.Errorf("keeping the answer: %w", err)
	}

	return n, nil
}
