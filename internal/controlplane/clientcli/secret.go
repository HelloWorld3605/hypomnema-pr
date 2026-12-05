package clientcli

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// The vault's secrets for a script (issue #1785): `secret list`, `secret get` and `secret run` call the agents'
// secret tools with this machine's token, a Bot's pi's or the owner's, as a worker's `hypomnema secret` does with
// its Dispatch's key (agenttool.SecretClient). `secret reads` is the owner's record of every read.

// secretCommand runs one of the secret tools' commands: verb and the arguments after it.
func secretCommand(verb string) func(ctx context.Context, e *env, fs *flag.FlagSet) error {
	return func(ctx context.Context, e *env, fs *flag.FlagSet) error {
		cfg, err := LoadConfig(e.home)
		if err != nil {
			return err
		}

		client := agenttool.SecretClient{URL: cfg.URL, Key: cfg.Token, HTTP: &http.Client{CheckRedirect: sameOrigin}}

		return client.Main(ctx, append([]string{verb}, fs.Args()...), e.in, e.out, os.Stderr)
	}
}

// secretReads lists who read the vault's values.
func secretReads(ctx context.Context, e *env, fs *flag.FlagSet) error {
	limit, err := strconv.Atoi(str(fs, "limit"))
	if err != nil {
		return fmt.Errorf("%w: --limit takes a number", ErrUsage)
	}

	resp, err := e.api.ListSecretReadsWithResponse(ctx, &openapi.ListSecretReadsParams{
		Secret: optional(fs, "secret"), Limit: &limit,
	})
	if err != nil {
		return fmt.Errorf("reaching the control plane: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing the secrets' reads", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, r := range resp.JSON200.Data {
			var where string

			switch {
			case r.DispatchId != "":
				where = "dispatch " + r.DispatchId
				if r.RunId != "" {
					where += " of run " + r.RunId
				}
			case r.ChatId != "":
				where = "bot " + r.Bot + " in chat " + r.ChatId
			default:
				where = r.TokenId
			}

			via := ""
			if r.Tool {
				via = " (tool)"
			}

			e.printf("%s  %-24s %-8s %s%s\n", r.At.Local().Format(time.DateTime), r.Secret, r.Actor, where, via)
		}
	})
}

func secretCommands() []command {
	return []command{
		{
			name: "secret list", offline: true, literalArgs: true,
			summary: "the names of the vault's secrets, never a value (a Bot's pi, a worker and the owner)",
			run:     secretCommand("list"),
		},
		{
			name: "secret get", args: "<name> [--key KEY]", min: 1, max: 3, offline: true, literalArgs: true,
			summary: "print one secret's value for a pipe; the read is recorded and the value masked in what " +
				"Hypomnema keeps",
			run: secretCommand("get"),
		},
		{
			name: "secret run", args: "<name> --env VAR [--key KEY] -- <command> [args...]", min: 5, max: -1,
			offline: true, literalArgs: true,
			summary: "run one command with a secret's value in its environment as VAR, never in its arguments",
			run:     secretCommand("run"),
		},
		{
			name: "secret reads", summary: "who read the vault's values, newest first: the owner, the host, a Bot or " +
				"a worker, with the chat, Run or Dispatch (owner only)",
			flags: func(fs *flag.FlagSet) {
				fs.String("secret", "", "only the reads of this secret")
				fs.Int("limit", 100, "how many reads, at most 500")
				jsonFlag(fs)
			},
			run: secretReads,
		},
	}
}
