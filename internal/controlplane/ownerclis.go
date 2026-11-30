package controlplane

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The owner's view of the fleet's agent CLIs on the server (issue #919), as the Machines page shows it: the switch,
// each CLI's choice, latest release and the version nodes are told, then what each node uses and any failed update.

// clisUsage is how `nodes clis` is called.
const clisUsage = "nodes clis [on|off | fix <cli> <version>|automatic | retry <cli>]"

func (o *owner) clis(ctx context.Context, args []string) error {
	clis := o.agentCLIs
	if err := clis.KeepPins(ctx); err != nil {
		return err
	}

	switch {
	case len(args) == 0:
	case len(args) == 1 && (args[0] == "on" || args[0] == "off"):
		if err := clis.SetOn(ctx, args[0] == "on"); err != nil {
			return err
		}
	case len(args) == 3 && args[0] == "fix":
		version := args[2] //nolint:gosec // G602: the case checks len(args) == 3.
		if version == "automatic" {
			version = ""
		}

		if err := clis.Choose(ctx, args[1], version); err != nil {
			return err
		}
	case len(args) == 2 && args[0] == "retry":
		if err := clis.Retry(ctx, args[1]); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: %s", ErrUsage, clisUsage)
	}

	fleet, err := clis.Fleet(ctx)
	if err != nil {
		return err
	}

	nodes, err := o.svc.ListNodes(ctx)
	if err != nil {
		return err
	}

	o.printClis(fleet, nodes)

	return nil
}

func (o *owner) printClis(fleet agentclis.Fleet, nodes []orchestration.Node) {
	if fleet.On {
		o.printf("agent CLI updates: on\n")
	} else {
		o.printf("agent CLI updates: off; nodes are told this release's pins (omp, opencode) and no Claude Code " +
			"or Codex\n")
	}

	for _, c := range fleet.CLIs {
		choice := "automatic"
		if c.Fixed != "" {
			choice = "fixed at " + c.Fixed
		}

		latest := "latest " + orDash(c.Latest)
		if !c.LookedAt.IsZero() {
			latest += " (looked up " + c.LookedAt.Format(time.RFC3339) + ")"
		}

		if c.LookupError != "" {
			latest += "; last lookup failed: " + c.LookupError
		}

		var sizes []string
		for _, system := range c.Systems() {
			sizes = append(sizes, fmt.Sprintf("%s %d MB", system, (c.Downloads[system]+1<<20-1)>>20))
		}

		o.printf("%s\ttarget %s\t%s\t%s\tretries %d\t%s\n", c.Name, orDash(c.Target), choice, latest, c.Retry,
			strings.Join(sizes, ", "))
	}

	for _, n := range nodes {
		var parts []string

		for _, r := range n.Runtimes {
			if !isAgentCLI(r.Runtime) {
				continue
			}

			part := r.Runtime + " " + r.Version
			if r.Managed {
				part += " (own copy)"
			}

			parts = append(parts, part)
		}

		for _, t := range n.Tools {
			if !isAgentCLI(t.Name) || (t.Wanted == "" && t.Error == "") {
				continue
			}

			part := t.Name + " " + orDash(t.Wanted) + " not used: " + orDash(t.Error)
			if t.Tries > 0 {
				part += fmt.Sprintf(", try %d of 3", t.Tries)
			}

			if t.RetryAt != nil {
				part += ", next " + t.RetryAt.Format(time.RFC3339)
			}

			parts = append(parts, part)
		}

		o.printf("%s\t%s\t%s\n", n.Name, n.System.DaemonVersion, strings.Join(parts, "; "))
	}
}

func isAgentCLI(name string) bool {
	for _, c := range agentclis.Names() {
		if c == name {
			return true
		}
	}

	return false
}
