package clientcli

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// theDecisions keeps the decision order in memory; the catalog is the gateway's three models of the default order
// and OpenRouter's free LingDT, and a model outside it is refused as the gateway refuses it.
type theDecisions struct {
	order   []string
	catalog map[string]modelgateway.DecisionModel
}

var decisionCatalog = map[string]modelgateway.DecisionModel{
	"opencode-free/jev-1.13-free": {
		Name: "opencode-free/jev-1.13-free", FullName: "Jev 1.13 Free", Provider: "opencode-free",
		ProviderKind: "opencode_free", ProviderName: "OpenCode Free", Keyless: true, Free: true,
	},
	"openrouter/typesafe/jev-1.13": {
		Name: "openrouter/typesafe/jev-1.13", FullName: "TypeSafe: Jev 1.13", Provider: "openrouter",
		ProviderKind: "openrouter", ProviderName: "OpenRouter", Runtime: "openrouter",
	},
	"openrouter/antdigital/lingdt-decision-fast-1.0:free": {
		Name: "openrouter/antdigital/lingdt-decision-fast-1.0:free", FullName: "Ant Digital: LingDT Decision Fast 1.0 (free)",
		Provider: "openrouter", ProviderKind: "openrouter", ProviderName: "OpenRouter", Runtime: "openrouter", Free: true,
	},
}

func (d *theDecisions) DecisionModels(context.Context) ([]modelgateway.DecisionModel, error) {
	cat := d.catalog
	if cat == nil {
		cat = decisionCatalog
	}

	out := make([]modelgateway.DecisionModel, 0, len(d.order))
	for _, m := range d.order {
		out = append(out, cat[m])
	}

	return out, nil
}

func (d *theDecisions) DecisionCounts(
	context.Context, time.Time, []string,
) (map[string]modelgateway.DecisionCount, error) {
	return map[string]modelgateway.DecisionCount{"openrouter/typesafe/jev-1.13": {
		Today: modelgateway.DecisionTally{Answered: 2, CostMicros: 32},
		Month: modelgateway.DecisionTally{Answered: 5, Failed: 1, CostMicros: 3200},
	}}, nil
}

func (d *theDecisions) SetDecisionOrder(_ context.Context, models []string) error {
	for _, m := range models {
		if _, ok := decisionCatalog[m]; !ok {
			return fmt.Errorf("%w: %q is not a decision model", modelgateway.ErrInvalid, m)
		}
	}

	d.order = slices.Clone(models)

	return nil
}

func (d *theDecisions) Decide(context.Context, []byte) (modelgateway.DecisionAnswer, error) {
	return modelgateway.DecisionAnswer{}, nil
}

// Scenario: the owner lists the decision models from the terminal, in their order, each with its state, full name,
// accounts and usage; puts the paid Jev first and OpenRouter's free LingDT after it; and is refused a chat model,
// which no decision provider has, the order staying his.
func TestTheOwnerOrdersTheDecisionModelsFromTheTerminal(t *testing.T) {
	t.Parallel()

	d := &theDecisions{order: []string{"opencode-free/jev-1.13-free", "openrouter/typesafe/jev-1.13"}}
	w := newWorldWith(t, nil, func(s *clientapi.Server) { s.WithDecisions(d) })
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "decisions")
	require.NoError(t, err)
	assert.Equal(t, "1\topencode-free/jev-1.13-free\tready\tJev 1.13 Free\tno key needed\t"+
		"today 0 answered, 0 failed; this month 0 answered, 0 failed\n"+
		"2\topenrouter/typesafe/jev-1.13\tnot set up\tTypeSafe: Jev 1.13\t0 accounts\t"+
		"today 2 answered, 0 failed; this month 5 answered, 1 failed, $0.0032\n", out)

	out, err = w.cmd(t, "decisions", "order", "openrouter/typesafe/jev-1.13",
		"openrouter/antdigital/lingdt-decision-fast-1.0:free")
	require.NoError(t, err)
	assert.Equal(t, []string{"openrouter/typesafe/jev-1.13", "openrouter/antdigital/lingdt-decision-fast-1.0:free"},
		d.order)
	assert.Contains(t, out, "1\topenrouter/typesafe/jev-1.13\t")
	assert.Contains(t, out, "2\topenrouter/antdigital/lingdt-decision-fast-1.0:free\tnot set up\t"+
		"Ant Digital: LingDT Decision Fast 1.0 (free)\t0 accounts\t")

	_, err = w.cmd(t, "decisions", "order", "openrouter/openai/gpt-4o")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not a decision model")
	assert.Equal(t, []string{"openrouter/typesafe/jev-1.13", "openrouter/antdigital/lingdt-decision-fast-1.0:free"},
		d.order)

	_, err = w.cmd(t, "decisions", "order")
	require.Error(t, err, "the order names at least one model")
}

// Scenario: a model whose provider was removed is listed as unavailable; the CLI does not label it "no key needed".
func TestUnavailableDecisionModelIsNotLabeledKeyless(t *testing.T) {
	t.Parallel()

	d := &theDecisions{
		order: []string{"gone/jev-1.13"},
		catalog: map[string]modelgateway.DecisionModel{
			"gone/jev-1.13": {
				Name: "gone/jev-1.13", Provider: "gone", Unavailable: `no provider "gone"`,
			},
		},
	}
	w := newWorldWith(t, nil, func(s *clientapi.Server) { s.WithDecisions(d) })
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "decisions")
	require.NoError(t, err)
	assert.NotContains(t, out, "no key needed")
	assert.Equal(t, "1\tgone/jev-1.13\tunavailable\tno provider \"gone\"\t-\t"+
		"today 0 answered, 0 failed; this month 0 answered, 0 failed\n", out)
}
