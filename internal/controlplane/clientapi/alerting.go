package clientapi

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
)

// The alerting layer's sources and findings (issue #1757): only the owner reads or changes them, as the other
// settings of the control plane's own work (the agent CLIs, the Lark Channels).

// Alerting is what the API asks of the alerting layer (internal/controlplane/alerting).
type Alerting interface {
	Sources(ctx context.Context) ([]alerting.SourceStatus, error)
	SetSource(ctx context.Context, name string, change alerting.SourceChange) (alerting.SourceStatus, error)
	Findings(ctx context.Context, q alerting.FindingsQuery) ([]alertingstore.Finding, error)
}

// WithAlerting gives the API the alerting layer.
func (s *Server) WithAlerting(a Alerting) *Server {
	s.alerting = a

	return s
}

var errNoAlerting = fmt.Errorf("%w: this control plane runs no alerting layer", orchestration.ErrUnavailable)

// ListAlertingSources answers each registered source.
func (s *Server) ListAlertingSources(ctx context.Context, _ openapi.ListAlertingSourcesRequestObject,
) (openapi.ListAlertingSourcesResponseObject, error) {
	if s.alerting == nil {
		return nil, errNoAlerting
	}

	sources, err := s.alerting.Sources(ctx)
	if err != nil {
		return nil, err
	}

	out := openapi.AlertingSourceList{Data: make([]openapi.AlertingSource, 0, len(sources))}
	for _, src := range sources {
		out.Data = append(out.Data, toAlertingSource(src))
	}

	return openapi.ListAlertingSources200JSONResponse(out), nil
}

// SetAlertingSource switches a source on or off and names its Connection and Bot.
func (s *Server) SetAlertingSource(ctx context.Context, req openapi.SetAlertingSourceRequestObject,
) (openapi.SetAlertingSourceResponseObject, error) {
	if s.alerting == nil {
		return nil, errNoAlerting
	}

	src, err := s.alerting.SetSource(ctx, req.Source, alerting.SourceChange{
		Enabled: req.Body.Enabled, Connection: req.Body.Connection, Bot: req.Body.Bot,
	})
	if err != nil {
		return nil, err
	}

	return openapi.SetAlertingSource200JSONResponse(toAlertingSource(src)), nil
}

// ListAlertingFindings answers the open findings, or every recent one.
func (s *Server) ListAlertingFindings(ctx context.Context, req openapi.ListAlertingFindingsRequestObject,
) (openapi.ListAlertingFindingsResponseObject, error) {
	if s.alerting == nil {
		return nil, errNoAlerting
	}

	q := alerting.FindingsQuery{Source: val(req.Params.Source)}
	if req.Params.State != nil {
		if !req.Params.State.Valid() {
			return nil, fmt.Errorf("%w: state is open or all", orchestration.ErrInvalid)
		}

		q.All = *req.Params.State == openapi.ListAlertingFindingsParamsStateAll
	}

	findings, err := s.alerting.Findings(ctx, q)
	if err != nil {
		return nil, err
	}

	out := openapi.AlertingFindingList{Data: make([]openapi.AlertingFinding, 0, len(findings))}
	for _, f := range findings {
		out.Data = append(out.Data, toAlertingFinding(f))
	}

	return openapi.ListAlertingFindings200JSONResponse(out), nil
}

func toAlertingSource(src alerting.SourceStatus) openapi.AlertingSource {
	return openapi.AlertingSource{
		Name: src.Name, Enabled: src.Enabled, Connection: src.Connection, Integration: ptr(src.Integration),
		Bot: src.Bot, EverySeconds: int64(src.Every.Seconds()), LastSuccessAt: src.LastSuccess,
		LastAttemptAt: src.LastAttempt, LastError: ptr(src.LastError), PaidToday: src.PaidToday,
		PaidCap: src.PaidCap, Health: openapi.AlertingHealth(src.Health),
	}
}

func toAlertingFinding(f alertingstore.Finding) openapi.AlertingFinding {
	out := openapi.AlertingFinding{
		Id: f.ID, Source: f.Source, Subject: f.Subject, Rule: f.Rule, Title: f.Title,
		Severity: openapi.AlertingSeverity(f.Severity), State: openapi.AlertingFindingState(f.State),
		Labels: f.Labels, Blocks: make([]openapi.AlertingBlock, 0, len(f.Blocks)), StartsAt: f.StartsAt,
		LastSeenAt: f.LastSeenAt, EndsAt: f.EndsAt, NotifiedAt: f.NotifiedAt,
	}

	if out.Labels == nil {
		out.Labels = map[string]string{}
	}

	if f.NotifiedSeverity != "" {
		out.NotifiedSeverity = new(openapi.AlertingSeverity(f.NotifiedSeverity))
	}

	for _, b := range f.Blocks {
		block := openapi.AlertingBlock{
			Kind: openapi.AlertingBlockKind(b.Kind), Text: ptr(b.Text), Url: ptr(b.URL), Name: ptr(b.Name),
			Content: ptr(b.Content),
		}

		if len(b.Headers) > 0 {
			block.Headers = &b.Headers
		}

		if len(b.Rows) > 0 {
			block.Rows = &b.Rows
		}

		out.Blocks = append(out.Blocks, block)
	}

	return out
}
