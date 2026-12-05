// Command hypomnema-node runs on every machine that does work. It dials out
// to the control plane; nothing connects to it.
//
//	hypomnema-node install --url URL [--home DIR] [--worktree-root DIR] [--no-start] [--device android]
//	                        install on this machine: copy the binary into the home, ask for the node
//	                        token (or read HYPOMNEMA_NODE_TOKEN), write the configuration, say hello,
//	                        and start a systemd user unit on Linux or a launchd LaunchAgent on macOS
//	                        (run by the install script)
//	hypomnema-node init --url URL --token-file FILE [--home DIR] [--worktree-root DIR]
//	                        write the configuration (the token is read from FILE)
//	hypomnema-node check [--home DIR]
//	                        say hello once and list the CLIs found
//	hypomnema-node run [--home DIR]
//	                        run the daemon until SIGINT or SIGTERM
//	hypomnema-node service [--home DIR]
//	                        print a systemd user unit (Linux) or launchd LaunchAgent plist (macOS)
//	hypomnema-node shim --dir DIR
//	                        run one worker (started by the daemon)
//	hypomnema-node mcp --dir DIR
//	                        the worker's ask and finish tools over stdio (started by the worker's CLI)
//	hypomnema-node gitssh -- ARGS
//	                        git's ssh for a repository cloned over SSH, with the control plane's key
//	                        (set as GIT_SSH_COMMAND by the daemon)
//	hypomnema-node gh DIR ARGS
//	                        the worker's gh with a fresh token of the owner's GitHub App (run by the
//	                        gh script the daemon puts first on the worker's PATH)
//	hypomnema-node git-credential get
//	                        git's credential helper for github.com, with a fresh token of the App's
//	hypomnema-node hypomnema DIR ci wait PR [--timeout 2h]
//	                        the worker's `hypomnema ci wait`: wait for a pull request's CI on the App's events
//	hypomnema-node agy-nc HOST PORT
//	                        loopback-only TCP stdio relay for `agy --ide-mcp-port` when the node has no system `nc`
//	hypomnema-node version  print the version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/kl3inIT/hypomnema/internal/node"
	"github.com/kl3inIT/hypomnema/internal/node/agy"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/githubapp"
	"github.com/kl3inIT/hypomnema/internal/node/gitssh"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/workertools"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

var hostGOOS = runtime.GOOS

var errUsage = errors.New("usage: hypomnema-node install --url URL [--home DIR] [--worktree-root DIR] " +
	"[--no-start] [--device android] | init --url URL --token-file FILE [--home DIR] " +
	"[--worktree-root DIR] | check | run | service | cleanup [--dry-run] [--home DIR] | " +
	"cleanup kill-scope [--yes] [--home DIR] DISPATCH | version")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)

	stop()

	if err != nil {
		// A tool run through the launcher ends with the tool's own code and says nothing more.
		var exit *agenttool.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}

		fmt.Fprintln(os.Stderr, "hypomnema-node:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}

	switch args[0] {
	case "version":
		_, err := fmt.Fprintln(stdout, platform.Version)

		return err
	case "install":
		fs := flag.NewFlagSet("install", flag.ContinueOnError)
		url := fs.String("url", "", "the control plane's URL")
		home := fs.String("home", "", "the node's home (default ~/.hypomnema-node)")
		root := fs.String("worktree-root", "", "where worktrees are made (default <home>/worktrees)")
		noStart := fs.Bool("no-start", false, "install the binary and the configuration only")
		device := fs.String("device", "", "the device this machine holds: android (default: as configured, none)")

		if err := fs.Parse(args[1:]); err != nil || *url == "" || fs.NArg() != 0 {
			return errUsage
		}

		dir, err := homeDir(*home)
		if err != nil {
			return err
		}

		exe, err := os.Executable()
		if err != nil {
			return err
		}

		return node.Install(ctx, node.InstallOptions{
			Home: dir, URL: *url, WorktreeRoot: *root, Exe: exe, Token: os.Getenv(node.TokenEnv), NoStart: *noStart,
			Device: *device,
		}, stdout)
	case "init":
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		url := fs.String("url", "", "the control plane's URL")
		tokenFile := fs.String("token-file", "", "a file holding the node token from `hypomnema nodes add`")
		home := fs.String("home", "", "the node's home (default ~/.hypomnema-node)")
		root := fs.String("worktree-root", "", "where worktrees are made (default <home>/worktrees)")

		if err := fs.Parse(args[1:]); err != nil || *url == "" || *tokenFile == "" {
			return errUsage
		}

		dir, err := homeDir(*home)
		if err != nil {
			return err
		}

		if err := node.Init(dir, *url, *tokenFile, *root); err != nil {
			return err
		}

		_, err = fmt.Fprintf(stdout, "configuration written to %s; the token file can now be deleted\n", dir)

		return err
	case "check", "run", "service":
		fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
		home := fs.String("home", "", "the node's home (default ~/.hypomnema-node)")

		if err := fs.Parse(args[1:]); err != nil {
			return errUsage
		}

		dir, err := homeDir(*home)
		if err != nil {
			return err
		}

		switch args[0] {
		case "check":
			return node.Check(ctx, dir, stdout)
		case "run":
			return node.Run(ctx, dir, platform.NewLogger(stdout, platform.LogConfig{}, "hypomnema-node"))
		default:
			exe, err := os.Executable()
			if err != nil {
				return err
			}

			out, err := node.Service(hostGOOS, exe, dir)
			if err != nil {
				return err
			}

			_, err = fmt.Fprint(stdout, out)

			return err
		}
	case "cleanup":
		if len(args) > 1 && args[1] == "kill-scope" {
			return killScope(ctx, args[2:], stdout)
		}

		// The record of the node's last cleanup pass, or a pass of the running node that removes nothing (issue
		// #1472).
		fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
		home := fs.String("home", "", "the node's home (default ~/.hypomnema-node)")
		dryRun := fs.Bool("dry-run", false, "run every check of a pass on the running node and remove nothing")

		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
			return errUsage
		}

		dir, err := homeDir(*home)
		if err != nil {
			return err
		}

		return node.Cleanup(ctx, dir, *dryRun, stdout)
	case "tool":
		// What the script named after a tool runs for a worker (issue #103): the tool, with a fresh token of an
		// account the worker's Run was given. The worker's environment says where and with which key.
		if len(args) < 2 {
			return errUsage
		}

		return agenttool.FromEnv().Run(ctx, args[1], args[2:])
	case gitssh.Subcommand:
		return gitssh.Main(ctx, args[1:])
	case githubapp.GHSubcommand:
		// The worker's gh on a repository the owner's GitHub App covers, with a fresh token of the App's (issue #1262).
		return githubapp.MainGH(ctx, args[1:])
	case githubapp.CredentialSubcommand:
		return githubapp.MainCredential(ctx, args[1:], os.Stdin, stdout)
	case githubapp.CLISubcommand:
		// The worker's `hypomnema ci wait <pr>` (issue #1262).
		return githubapp.MainCLI(ctx, args[1:], stdout, os.Stderr)
	case diskguard.ScopedSubcommand:
		return diskguard.ScopedExec(args[1:])
	case agy.NCSubcommand:
		return agy.MainNC(ctx, args[1:], os.Stdin, stdout)
	case "shim", "mcp":
		fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
		dir := fs.String("dir", "", "the worker's directory (shim) or bridge directory (mcp)")

		if err := fs.Parse(args[1:]); err != nil || *dir == "" {
			return errUsage
		}

		if args[0] == "mcp" {
			return workertools.Serve(ctx, os.Stdin, stdout, *dir)
		}

		return shim.Main(ctx, *dir)
	default:
		return errUsage
	}
}

func homeDir(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}

	return node.DefaultHome()
}

// killScope is `hypomnema-node cleanup kill-scope [--yes] [--home DIR] DISPATCH`, the owner's command that kills the
// verified scope of one Dispatch that is not live on the node (issue #1705); without --yes it says what it would kill.
// The flags may come before or after the Dispatch's id.
func killScope(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("cleanup kill-scope", flag.ContinueOnError)
	home := fs.String("home", "", "the node's home (default ~/.hypomnema-node)")
	yes := fs.Bool("yes", false, "kill the scope; without it, only say what would be killed")

	if err := fs.Parse(args); err != nil || fs.NArg() < 1 {
		return errUsage
	}

	id := fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil || fs.NArg() != 0 {
		return errUsage
	}

	dir, err := homeDir(*home)
	if err != nil {
		return err
	}

	return node.KillScope(ctx, dir, id, *yes, stdout)
}
