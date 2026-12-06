// Command hypomnema runs the control plane and the owner's commands.
//
// On the server, with the database (HYPOMNEMA_DATABASE_PATH):
//
//	hypomnema migrate                          bring the database schema up to this version
//	hypomnema serve                            serve the APIs and run the scheduler until SIGINT or SIGTERM
//	hypomnema doctor [--json]                  inspect the running install read-only and report its health (#511)
//	hypomnema nodes add <name> [--max N]       register a node; prints its token once
//	hypomnema nodes list
//	hypomnema nodes drain|resume|rm <node>     stop new work on it, take work again, or remove it
//	hypomnema nodes rename <node> <new name>   give it another name; nothing else about it changes
//	hypomnema nodes set <node> [--max N|none] [--reserve-cpu C] [--reserve-memory M]   its optional cap, and what
//	                                           is kept back from its CPUs and memory for what else runs there
//	hypomnema nodes token add <node> <name>    one more token for a node; printed once
//	hypomnema nodes token list <node>
//	hypomnema nodes token revoke <token id>
//	hypomnema nodes clis                       the agent CLIs every node keeps: the switch, each CLI's target and
//	                                           latest release, and what each node uses or why an update failed
//	hypomnema nodes clis on|off                follow the CLIs' releases on every node, or the release's pins only
//	hypomnema nodes clis fix <cli> <version>|automatic   hold a CLI at a version a node used, or follow its latest
//	hypomnema nodes clis retry <cli>           ask every node to try the CLI's release again
//	hypomnema machines providers add <name> --kind aws --key vault:<secret> --region R --size S [--max N] [--option name=value]…
//	hypomnema machines providers list | rm <name> | check <name>
//	hypomnema machines create <name> --provider P [--region R] [--size S] [--max N] [--device android]   a node on a new machine
//	hypomnema machines stop|start <node>       turn a provider's machine off, keeping its disk, or on again
//	hypomnema accounts add <runtime> <label>   record an account whose CLI is logged in on a node (no secret)
//	hypomnema accounts login codex|antigravity [--label L]   log a subscription in here; its tokens go to the vault
//	hypomnema accounts list
//	hypomnema accounts models <account>        the models the vendor serves the account, with the quota left
//	hypomnema accounts models <account> --all  every row of an Antigravity account's list, with why one is left out
//	hypomnema accounts limits <account>        what is left of a Claude or Codex subscription's windows
//	hypomnema accounts refresh|rm <account>    refresh the tokens now, or remove the account and its tokens
//	hypomnema tokens add <name> [--kind owner|coordinator]   make a client API token; prints it once
//	hypomnema tokens list
//	hypomnema tokens revoke <token id>
//	hypomnema secrets keygen [id]              print a new root key for the vault (HYPOMNEMA_VAULT_KEYS)
//	hypomnema secrets add <name> --from-file FILE|- [--kind generic|oauth_token_set] [--meta key=value]…
//	hypomnema secrets list                     names, kinds, versions and key ids; never a value
//	hypomnema secrets show <name>              print one secret's value; the read is recorded
//	hypomnema secrets rotate <name> --from-file FILE|-
//	hypomnema secrets rm <name>                refused while a provider or an account names the secret
//	hypomnema secrets rewrap                   wrap every data key under the active root key
//	hypomnema push regenerate-keys            new VAPID keys for Web Push; removes every subscribed device
//	hypomnema gateway models apply FILE        declare a model the gateway serves (a YAML document)
//	hypomnema gateway models list | rm <name>
//	hypomnema gateway keys add <name> [--models a,b] [--endpoints search,fetch,images,audio,decisions|none]
//	                                           [--accounts a,b] [--search-order codex,claude,exa]
//	                                           make a gateway key; prints it once
//	hypomnema gateway keys list | revoke <key id>
//	hypomnema gateway keys set <key id> [--name NAME] [--models a,b|*] [--endpoints search,fetch,images,audio,decisions|none|*]
//	                                           [--accounts a,b|*] [--search-order codex,claude,exa|settings]
//	                                           --accounts: the only accounts it may use (* every account);
//	                                           --search-order: web search providers it asks first (settings: the
//	                                           order of Settings)
//	hypomnema gateway keys show-value <key id>
//	hypomnema gateway usage [--limit N]         the latest requests the gateway served
//	hypomnema gateway usage --by provider|account [--period 7d]
//	                                           the text models' speed and reliability
//	hypomnema gateway router-bench [--n N] [--cheap m1,m2] [--judge M] [--seed S] [--dry-run] [--json]
//	                                           offline replay benchmark for System One chat routing (#2008)
//
// Anywhere, over the client API (after login):
//
//	hypomnema login --url URL --token-file FILE
//	hypomnema run --repo owner/name [--base B] [--profile P] [--runtime X] [--model M] [--detach] <objective>
//	hypomnema runs create|list|show|finish|cancel|wait …
//	hypomnema tasks create|show|cancel|reopen|follow-up|send …
//	hypomnema questions [show|forward] …, hypomnema answer <question> <answer>
//	hypomnema whoami
//	hypomnema skills get|install …              the coordinator skill (no login needed)
//
// `hypomnema <command> --help` lists a command's flags; every one takes --json.
//
//	hypomnema version                          print the version
//	hypomnema files serve --root DIR           answer one question about a Bot's folder under DIR (issue #255)
//	hypomnema update --user U --home DIR       put a newer release of the control plane in place, as root (#279)
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/kl3inIT/hypomnema/internal/controlplane"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

var errUsage = errors.New("usage: hypomnema migrate | serve | doctor [--json] | version | " +
	"nodes add|list|drain|resume|rm|rename|set|token | machines providers|create | accounts add|login|list|refresh|rm | " +
	"tokens add|list|revoke | users add|passwd|list | secrets keygen|add|list|rotate|rm|rewrap | push regenerate-keys | " +
	"gateway models|keys … | login --url URL --token-file FILE | run --repo owner/name <objective> | " +
	"runs … | tasks … | questions … | whoami | skills get|install | " +
	"answer <question> <answer> | questions | files serve --root DIR | update --user U --home DIR")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runMain(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)

	stop()

	if code != 0 {
		os.Exit(code)
	}
}

func runMain(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	err := run(ctx, args, getenv, stdout)
	if err == nil {
		return 0
	}

	// A tool run through the launcher ends with the tool's own code and says nothing more.
	if code, ok := exitCode(err); ok {
		return code
	}

	_, _ = fmt.Fprintln(stderr, "hypomnema:", err)

	return 1
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}

	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintf(stdout, "%s\n\nover the client API (after login):\n%s\n\n"+
			"`hypomnema <command> --help` lists a command's flags.\n", errUsage, clientcli.Usage())

		return err
	}

	if args[0] == "tool" {
		return tool(ctx, args[1:], stdout)
	}

	if args[0] == "files" {
		return files(ctx, args[1:], os.Stdin, stdout)
	}

	if args[0] == "update" {
		return update(ctx, args[1:], stdout)
	}

	if args[0] == "version" {
		if len(args) != 1 {
			return errUsage
		}

		_, err := fmt.Fprintln(stdout, platform.Version)

		return err
	}

	if clientcli.Handles(args) {
		home, err := clientcli.DefaultHome()
		if err != nil {
			return err
		}

		return clientcli.Command(ctx, home, args, os.Stdin, stdout)
	}

	cfg, err := controlplane.LoadConfig(getenv)
	if err != nil {
		return err
	}

	switch args[0] {
	case "migrate", "serve":
		if len(args) != 1 {
			return errUsage
		}

		if args[0] == "migrate" {
			return controlplane.Migrate(ctx, cfg, stdout)
		}

		return controlplane.Serve(ctx, cfg, stdout)
	default:
		err := controlplane.Command(ctx, cfg, args, os.Stdin, stdout)
		if errors.Is(err, controlplane.ErrUsage) {
			return errors.Join(err, errUsage)
		}

		return err
	}
}
