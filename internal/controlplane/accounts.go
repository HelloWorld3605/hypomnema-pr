package controlplane

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The owner's commands for accounts. An account is added by hand when its
// CLI was logged in on a node, or logged in here (issue #20, step 2): then
// its tokens are in the vault and the control plane refreshes them.

const accountsUsage = "accounts add <runtime> <label> [--token FILE|-] | " +
	"accounts login codex|antigravity|claude [--label L] | " +
	"accounts list | accounts disable <account> | accounts enable <account> | accounts models <account> [--all] | accounts limits <account> | " +
	"accounts refresh <account> | accounts rm <account>"

// maxPastedBytes bounds the address the owner pastes to finish a login.
const maxPastedBytes = 16 * 1024

// newSubscriptions returns the service that logs subscription accounts in and
// refreshes them, with every vendor there is.
func newSubscriptions(
	cfg Config, svc *orchestration.Service, secrets *vault.Service, logger *slog.Logger,
) *subscription.Service {
	clock := platform.SystemClock{}

	return subscription.New(svc, secrets, clock, logger,
		subscription.NewCodex(cfg.CodexIssuer, clock), subscription.NewAntigravity(cfg.Antigravity, clock),
		subscription.NewClaude(cfg.Claude, clock), subscription.NewOpenCodeGo("", clock),
		subscription.NewOpenRouter(), subscription.NewQoder(cfg.Qoder, clock))
}

func (o *owner) accounts(ctx context.Context, args []string) error {
	usage := fmt.Errorf("%w: %s", ErrUsage, accountsUsage)

	switch {
	case len(args) == 3 && args[0] == "add":
		//nolint:gosec // G602 false positive: this case holds only when len(args) == 3
		a, err := o.svc.AddAccount(ctx, args[1], args[2])
		if err != nil {
			return err
		}

		o.printf("account %s (%s %s)\n", a.ID, a.Runtime, a.Label)

		return nil
	case len(args) == 5 && args[0] == "add" && args[3] == "--token":
		//nolint:gosec // G602 false positive: this case holds only when len(args) == 5
		return o.accountsAddToken(ctx, args[1], args[2], args[4])
	case len(args) == 2 && (args[0] == "disable" || args[0] == "enable"):
		// Placement passes a disabled account over; its token and its record stay.
		change, done := o.svc.DisableAccount, "disabled: no new work runs under it"
		if args[0] == "enable" {
			change, done = o.svc.EnableAccount, "enabled"
		}

		if err := change(ctx, args[1]); err != nil {
			return err
		}

		o.printf("account %s %s\n", args[1], done)

		return nil
	case len(args) >= 2 && args[0] == "login":
		return o.accountsLogin(ctx, args[1], args[2:])
	case len(args) == 1 && args[0] == "list":
		return o.accountsList(ctx)
	case len(args) == 2 && args[0] == "refresh":
		a, err := o.subscriptions.Refresh(ctx, args[1])
		if errors.Is(err, subscription.ErrNothingToRefresh) {
			// A key has no token to refresh: its account is read again instead (issue #1752).
			got, _, err := o.keys.reread(ctx, args[1])
			if err != nil {
				return err
			}

			o.printf("account %s holds a key, which has nothing to refresh; read again: %s\n", args[1],
				describeReading(got))

			return nil
		}

		if err != nil {
			return err
		}

		o.printf("account %s refreshed; %s\n", a.ID, tokenEnd(a))

		return nil
	case len(args) == 3 && args[0] == "models" && args[2] == "--all":
		rows, err := o.subscriptions.Roster(ctx, args[1])
		if err != nil {
			return err
		}

		for _, r := range rows {
			o.printf("%s\tisInternal=%t\tdisabled=%t\tdenied=%t\n", r.Name, r.Internal, r.Disabled, r.Denied)
		}

		return nil
	case len(args) == 2 && args[0] == "models":
		models, err := o.subscriptions.Models(ctx, args[1])
		if err != nil {
			return err
		}

		for _, m := range models {
			left, reset := "quota not given", ""
			if m.Remaining >= 0 {
				left = fmt.Sprintf("%d%% left", int(m.Remaining*100+0.5))
			}

			if !m.ResetsAt.IsZero() {
				reset = "resets " + m.ResetsAt.UTC().Format(time.RFC3339)
			}

			limits := ""
			if m.Window > 0 || m.Output > 0 {
				limits = fmt.Sprintf("window %d, out %d", m.Window, m.Output)
			}

			o.printf("%s\t%s\t%s\t%s\n", m.Name, left, reset, limits)
		}

		return nil
	case len(args) == 2 && args[0] == "limits":
		// What is left of each window, as the pages of the references say it
		// (T3 Code UsageLimits.tsx: "N% left", "Resets …"; issue #199).
		limits, err := o.subscriptions.Limits(ctx, args[1], true)
		if err != nil {
			return err
		}

		for _, w := range limits.Windows {
			reset := ""
			if !w.ResetsAt.IsZero() {
				reset = "resets " + w.ResetsAt.UTC().Format(time.RFC3339)
			}

			o.printf("%s\t%d%% left\t%s\n", w.Name, int(100-w.UsedPercent+0.5), reset)
		}

		return nil
	case len(args) == 2 && args[0] == "rm":
		if err := o.subscriptions.Remove(ctx, args[1]); err != nil {
			return err
		}

		o.printf("account %s and its tokens removed\n", args[1])

		return nil
	default:
		return usage
	}
}

// accountsLogin logs a subscription in. The owner opens a link on any machine
// with a browser; nothing is opened on the server.
func (o *owner) accountsLogin(ctx context.Context, runtime string, args []string) error {
	fs := flag.NewFlagSet("accounts login", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	label := fs.String("label", "", "the account's name for the owner (default: its email)")

	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return fmt.Errorf("%w: %s", ErrUsage, accountsUsage)
	}

	if !o.vaultReady {
		return fmt.Errorf("%w: a login's tokens are kept in the vault; set its root key first (secrets keygen)",
			vault.ErrNotConfigured)
	}

	attempt, err := o.subscriptions.Begin(ctx, runtime)
	if err != nil {
		return err
	}

	var pasted string

	if attempt.Paste {
		o.printf("Open this link in a browser on any machine and sign in:\n\n  %s\n\n"+
			"The browser ends on a page that does not load. Copy its whole address and paste it here, within %s:\n",
			attempt.URL, minutes(attempt.ExpiresIn))

		line, err := bufio.NewReader(io.LimitReader(o.in, maxPastedBytes)).ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || strings.TrimSpace(line) == "") {
			return fmt.Errorf("%w: no address was pasted", ErrUsage)
		}

		pasted = line
	} else {
		o.printf("Open this link in a browser on any machine and sign in:\n\n  %s\n\n"+
			"Then enter this code there, within %s:\n\n  %s\n\nWaiting for the login…\n",
			attempt.URL, minutes(attempt.ExpiresIn), attempt.UserCode)
	}

	a, err := o.subscriptions.Complete(ctx, attempt, pasted, *label)
	if err != nil {
		return err
	}

	o.printf("account %s (%s %s), plan %s; %s\n", a.ID, a.Runtime, a.Label, orDash(a.Plan), tokenEnd(a))

	return nil
}

func (o *owner) accountsList(ctx context.Context) error {
	accounts, err := o.subscriptions.List(ctx)
	if err != nil {
		return err
	}

	for _, a := range accounts {
		cooling := ""
		if a.CoolingUntil != nil {
			cooling = "cooling until " + a.CoolingUntil.Format(time.RFC3339)
			// Why, in the closed set, then the provider's words (issue #1305).
			why := a.CoolingReason
			if a.CoolingCode != "" {
				why = strings.TrimSuffix(a.CoolingCode+": "+why, ": ")
			}

			if why != "" {
				cooling += " (" + why + ")"
			}
		}

		// Google wants it verified (issue #822): it is passed over until its next try.
		if v := a.Verification; v != nil {
			cooling = strings.TrimSpace(cooling + " needs verification, next retry " + v.RetryAt.UTC().Format(time.RFC3339))
			if v.URL != "" {
				cooling += ": " + v.URL
			}
		}

		// Taken out of use for a cause only the owner ends (issues #1414, #1763): since when, why, and how long it
		// served from when it was added.
		if a.OffCode != "" && a.OffAt != nil {
			cooling = strings.TrimSpace(fmt.Sprintf("%s off since %s (%s), lived %s", cooling,
				a.OffAt.UTC().Format(time.RFC3339), strings.TrimSuffix(a.OffCode+": "+a.OffReason, ": "),
				orchestration.Lifetime(a.OffAt.Sub(a.CreatedAt))))
		}

		// When it was added, last, so the columns before keep their places (issue #1763).
		added := "added " + a.CreatedAt.UTC().Format(time.RFC3339)

		// An account whose CLI was logged in on a node has no more to show.
		if a.State == "" {
			o.printf("%s\t%s\t%s\t%s\t%s\t%s\n", a.ID, a.Runtime, a.Label, a.Status, cooling, added)

			continue
		}

		o.printf("%s\t%s\t%s\t%s\t%s\t%s\tplan %s\t%s\t%s\t%s\n", a.ID, a.Runtime, a.Label, a.Status, cooling,
			a.State, orDash(a.Plan), tokenEnd(a), refreshNote(a), added)
	}

	return nil
}

// tokenEnd says when an account's access token ends.
func tokenEnd(a subscription.Account) string {
	if a.AccessTokenExpiresAt == nil {
		return "token end unknown"
	}

	return "token until " + a.AccessTokenExpiresAt.UTC().Format(time.RFC3339)
}

// refreshNote says why the last refresh failed, and when the next is tried.
func refreshNote(a subscription.Account) string {
	if a.Refresh.Error == "" {
		return ""
	}

	note := "last refresh failed: " + a.Refresh.Error
	if a.Refresh.RetryAt != nil {
		note += "; next try " + a.Refresh.RetryAt.UTC().Format(time.RFC3339)
	}

	return note
}

func minutes(d time.Duration) string { return fmt.Sprintf("%d minutes", int(d.Minutes())) }

func orDash(s string) string {
	if s == "" {
		return "-"
	}

	return s
}
