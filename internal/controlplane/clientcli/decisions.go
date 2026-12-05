package clientcli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// The decision models of POST /v1/systemone (issue #1751): `hypomnema decisions` lists them in the order a request
// without a model asks them, and `hypomnema decisions order` sets it, as `image providers` and `image order` do for
// the image providers. Settings → Decisions does the same.

func decisions(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.GetDecisionsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("reading the decision models: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("reading the decision models", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printDecisions(resp.JSON200) })
}

// printDecisions prints a line a model, in order: its turn, name, state, full name, accounts and usage.
func (e *env) printDecisions(d *openapi.Decisions) {
	for i, m := range d.Models {
		state := strings.ReplaceAll(string(m.State), "_", " ")
		if m.State == openapi.DecisionModelLinkStateResting && m.RestingUntil != nil {
			state += " until " + m.RestingUntil.Local().Format("15:04")
		}

		name := val(m.ModelName)
		if m.State == openapi.DecisionModelLinkStateUnavailable {
			name = val(m.UnavailableReason)
		}

		accounts := "no key needed"

		switch {
		case m.State == openapi.DecisionModelLinkStateUnavailable:
			accounts = "-"
		case m.Accounts == nil:
		case *m.Accounts == 1:
			accounts = "1 account"
		default:
			accounts = fmt.Sprintf("%d accounts", *m.Accounts)
		}

		cost := ""
		if m.Usage.MonthDollars != nil {
			cost = fmt.Sprintf(", $%.4f", *m.Usage.MonthDollars)
		}

		e.printf("%d\t%s\t%s\t%s\t%s\ttoday %d answered, %d failed; this month %d answered, %d failed%s\n", i+1,
			m.Model, state, name, accounts, m.Usage.Today.Answered, m.Usage.Today.Failed, m.Usage.Month.Answered,
			m.Usage.Month.Failed, cost)
	}
}

func decisionsOrder(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.SetDecisionOrderWithResponse(ctx, openapi.DecisionOrder{Models: fs.Args()})
	if err != nil {
		return fmt.Errorf("ordering the decision models: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("ordering the decision models", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printDecisions(resp.JSON200) })
}

func decisionsCommands() []command {
	return []command{
		{
			name:    "decisions",
			summary: "the decision models in the order a decision without a model asks them, with each one's state",
			flags:   jsonFlag, run: decisions,
		},
		{
			name: "decisions order", args: "<provider>/<model>...", min: 1, max: 20,
			summary: "the order a decision without a model asks the decision models in, each named once (owner)",
			flags:   jsonFlag, run: decisionsOrder,
		},
	}
}
