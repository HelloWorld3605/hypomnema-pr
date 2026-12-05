package controlplane

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/machines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

// The owner's commands that run on the server: they open the same database as
// `hypomnema serve`, whose writes SQLite serializes with theirs. Nodes,
// accounts and client tokens are set up here, since a client needs a token
// before it can call the client API; so are the vault's secrets, whose values
// are read from a file or standard input on this host and never travel through
// a chat. Everything else goes through that API (internal/controlplane/clientcli).

// ErrUsage marks a command line that is wrong.
var ErrUsage = errors.New("usage")

// Command runs one owner command: nodes, accounts, tokens, secrets or gateway. stdin
// is where `secrets add --from-file -` reads a value.
func Command(ctx context.Context, cfg Config, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return ErrUsage
	}

	// Making a root key needs no database: it is the first step of setting the vault up.
	if len(args) >= 2 && args[0] == "secrets" && args[1] == "keygen" {
		return secretsKeygen(args[2:], stdout)
	}

	// doctor inspects the install read-only and still reports when the database is missing or unmigrated (issue #511).
	if args[0] == "doctor" {
		return doctorCommand(ctx, cfg, args[1:], stdout)
	}

	db, err := sqlite.Open(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // Closing at exit; nothing is left to report it to.

	if err := orchestration.CheckSchema(ctx, db); err != nil {
		return err
	}

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, cfg.VaultKeys, secretReferrers(svc))
	svc.WithShareVault(secrets.Copies())
	subscriptions := newSubscriptions(cfg, svc, secrets, slog.New(slog.DiscardHandler))
	o := &owner{
		publicURL: cfg.PublicURL,
		httpAddr:  cfg.HTTPAddr,
		dbPath:    cfg.Database.Path,

		svc:           svc,
		vault:         secrets,
		vaultReady:    cfg.VaultKeys != nil,
		subscriptions: subscriptions,
		keys: keyReader{subs: subscriptions, models: subscription.NewVendorModels(subscriptions, svc.Profiles(),
			slog.New(slog.DiscardHandler))},
		machines: machineManager(svc, secrets, awsRoles(integration.New(svc, secrets, platform.SystemClock{},
			platform.NewID, integration.AWS())), cfg.PublicURL, platform.NewLogger(io.Discard, cfg.Log, binary)),
		gateway: modelgateway.New(db, platform.SystemClock{}, platform.NewID, gatewayProviders(svc),
			gatewaySecrets(secrets)).WithKeyVault(secrets).WithProviderList(gatewayProviderList(svc)),
		agentCLIs: agentclis.New(agentclis.Config{DB: db}),
		in:        stdin,
		out:       stdout,
	}

	switch args[0] {
	case "nodes":
		return o.nodes(ctx, args[1:])
	case "accounts":
		return o.accounts(ctx, args[1:])
	case "tokens":
		return o.tokens(ctx, args[1:])
	case "users":
		return o.users(ctx, args[1:])
	case "secrets":
		return o.secrets(ctx, args[1:])
	case "gateway":
		return o.gatewayCommand(ctx, args[1:])
	case "machines":
		return o.machinesCommand(ctx, args[1:])
	case "push":
		return o.push(ctx, args[1:])
	default:
		return ErrUsage
	}
}

type owner struct {
	// publicURL is the control plane's URL as nodes reach it; empty when not configured.
	publicURL string
	// httpAddr is the control plane's local HTTP listen address (e.g. 127.0.0.1:8080).
	httpAddr string
	// dbPath is the SQLite database path, used to derive the control plane home directory for fix commands.
	dbPath string
	svc    *orchestration.Service
	vault  *vault.Service
	// vaultReady says the vault has its root key and can seal a secret.
	vaultReady    bool
	subscriptions *subscription.Service
	// keys reads an account that holds a key again (issue #1752).
	keys     keyReader
	machines *machines.Manager
	gateway  *modelgateway.Service
	// agentCLIs is the fleet's agent CLIs (issue #919).
	agentCLIs *agentclis.Service
	in        io.Reader
	out       io.Writer
}

func (o *owner) printf(format string, a ...any) {
	_, _ = fmt.Fprintf(o.out, format, a...)
}

func (o *owner) nodes(ctx context.Context, args []string) error {
	switch {
	case len(args) >= 2 && args[0] == "add":
		fs := flag.NewFlagSet("nodes add", flag.ContinueOnError)
		limit := fs.Int("max", 0, "an optional cap on the Dispatches the node runs at once (0: none; its CPUs "+
			"and memory decide)")

		if err := fs.Parse(args[2:]); err != nil {
			return fmt.Errorf("%w: %w", ErrUsage, err)
		}

		n, token, err := o.svc.AddNode(ctx, args[1], *limit)
		if err != nil {
			return err
		}

		o.printf("node %s (%s), %s\n", n.Name, n.ID, nodeRoom(n))
		o.printf("token, shown only now; put it in the node's configuration and nowhere else:\n%s\n", token)
		o.printf("to install the node, run this on the machine and paste the token when asked:\n  %s\n",
			installCommand(o.publicURL))

		return nil
	case len(args) == 1 && args[0] == "list":
		nodes, err := o.svc.ListNodes(ctx)
		if err != nil {
			return err
		}

		for _, n := range nodes {
			state := "offline"
			if n.Connected {
				state = "connected"
			}

			if n.Machine != nil && (n.Machine.State != orchestration.MachineReady || n.Machine.Power != "") {
				state = machineState(n.Machine)
			}

			o.printf("%s\t%s\t%s\t%s\t%d/%s\t%s\t%s\t%s\t%s\n", n.ID, n.Name, n.Status, state, n.Active,
				nodeCap(n), requested(n), runtimes(n.Runtimes), system(n.System), device(n))
		}

		return nil
	case len(args) == 2 && (args[0] == "drain" || args[0] == "resume" || args[0] == "rm"):
		n, err := o.node(ctx, args[1])
		if err != nil {
			return err
		}

		change, done := o.svc.DrainNode, "drained: it takes no new work"

		switch args[0] {
		case "resume":
			change, done = o.svc.ResumeNode, "resumed"
		case "rm":
			change, done = o.machines.Remove, "removed; its tokens no longer work"
		}

		if err := change(ctx, n.ID); err != nil {
			return err
		}

		o.printf("node %s (%s) %s\n", n.Name, n.ID, done)

		return nil
	case len(args) == 3 && args[0] == "rename":
		n, err := o.node(ctx, args[1])
		if err != nil {
			return err
		}

		renamed, err := o.svc.RenameNode(ctx, n.ID, args[2])
		if err != nil {
			return err
		}

		o.printf("node %s (%s) is now %s\n", n.Name, n.ID, renamed.Name)

		return nil
	case len(args) >= 2 && args[0] == "set":
		return o.setNode(ctx, args[1], args[2:])
	case len(args) >= 1 && args[0] == "token":
		return o.nodeTokens(ctx, args[1:])
	case len(args) >= 1 && args[0] == "clis":
		return o.clis(ctx, args[1:])
	default:
		return ErrUsage
	}
}

// setNodeUsage is how `nodes set` is called (issue #731).
const setNodeUsage = "nodes set <node> [--max N|none] [--reserve-cpu C] [--reserve-memory M]"

// setNode changes a node's optional cap and what the owner keeps back from
// its capacity (issue #731).
func (o *owner) setNode(ctx context.Context, name string, args []string) error {
	fs := flag.NewFlagSet("nodes set", flag.ContinueOnError)
	limit := fs.String("max", "", "an optional cap on the Dispatches it runs at once, 1 to 64, or none")
	cpu := fs.String("reserve-cpu", "", "CPU kept back for what else runs on it: cores (1) or millicores (500m)")
	memory := fs.String("reserve-memory", "", "memory kept back for what else runs on it: bytes, or 2Gi, 512Mi")

	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || (*limit == "" && *cpu == "" && *memory == "") {
		return fmt.Errorf("%w: %s", ErrUsage, setNodeUsage)
	}

	// Every part is read before anything is written: one that cannot be read
	// changes nothing (PR #759).
	var change orchestration.NodeChange

	if *limit != "" {
		limitN := 0
		if *limit != "none" {
			n, err := strconv.Atoi(*limit)
			if err != nil || n < 1 {
				return fmt.Errorf("%w: --max is 1 to 64, or none", ErrUsage)
			}

			limitN = n
		}

		change.MaxDispatches = &limitN
	}

	// A part left out keeps what the node has.
	reserved, err := orchestration.ParseReserve(*cpu, *memory)
	if err != nil {
		return err
	}

	if *cpu != "" {
		change.ReservedCPUMillis = &reserved.CPUMillis
	}

	if *memory != "" {
		change.ReservedMemoryBytes = &reserved.MemoryBytes
	}

	n, err := o.node(ctx, name)
	if err != nil {
		return err
	}

	if n, err = o.svc.UpdateNode(ctx, n.ID, change); err != nil {
		return err
	}

	o.printf("node %s (%s), %s\n", n.Name, n.ID, nodeRoom(n))

	return nil
}

// nodeRoom says a node's cap, reserve and allocatable in one line.
func nodeRoom(n orchestration.Node) string {
	return fmt.Sprintf("cap %s, reserved %s, allocatable %s", nodeCap(n), resources(n.Reserved),
		resources(n.Allocatable))
}

// nodeCap is a node's optional cap, "-" for none.
func nodeCap(n orchestration.Node) string {
	if n.MaxDispatches == 0 {
		return "-"
	}

	return strconv.Itoa(n.MaxDispatches)
}

// requested is what a node's unsettled Dispatches ask for against its allocatable.
func requested(n orchestration.Node) string {
	return fmt.Sprintf("%s of %s", resources(n.Requested), resources(n.Allocatable))
}

// resources writes CPU in cores and memory in GiB.
func resources(r orchestration.Resources) string {
	return fmt.Sprintf("%.1f CPU %.1f GiB", float64(r.CPUMillis)/1000, float64(r.MemoryBytes)/(1<<30))
}

// nodeTokens adds, lists and revokes a node's tokens.
func (o *owner) nodeTokens(ctx context.Context, args []string) error {
	switch {
	case len(args) == 3 && args[0] == "add":
		//nolint:gosec // G602 false positive: this case holds only when len(args) == 3
		n, err := o.node(ctx, args[1])
		if err != nil {
			return err
		}

		//nolint:gosec // G602 false positive: this case holds only when len(args) == 3
		t, secret, err := o.svc.AddNodeToken(ctx, n.ID, args[2])
		if err != nil {
			return err
		}

		o.printf("token %s (%s) of node %s\n", t.Name, t.ID, n.Name)
		o.printf("shown only now; put it in the node's configuration and nowhere else:\n%s\n", secret)

		return nil
	case len(args) == 2 && args[0] == "list":
		//nolint:gosec // G602 false positive: this case holds only when len(args) == 2
		n, err := o.node(ctx, args[1])
		if err != nil {
			return err
		}

		tokens, err := o.svc.ListNodeTokens(ctx, n.ID)
		if err != nil {
			return err
		}

		for _, t := range tokens {
			state, used := "active", "never used"
			if t.RevokedAt != nil {
				state = "revoked " + t.RevokedAt.Format(time.RFC3339)
			}

			if t.LastUsedAt != nil {
				used = "used " + t.LastUsedAt.Format(time.RFC3339)
			}

			o.printf("%s\t%s\t%s\t%s\n", t.ID, t.Name, state, used)
		}

		return nil
	case len(args) == 2 && args[0] == "revoke":
		//nolint:gosec // G602 false positive: this case holds only when len(args) == 2
		id := args[1]
		if err := o.svc.RevokeNodeToken(ctx, id); err != nil {
			return err
		}

		o.printf("node token %s revoked\n", id)

		return nil
	default:
		return ErrUsage
	}
}

// installCommand is the line that installs a node from this control plane.
func installCommand(publicURL string) string {
	if publicURL == "" {
		publicURL = "https://<this control plane>"
	}

	return "curl -fsSL " + publicURL + nodeapi.PathInstallScript + " | sh"
}

// node finds a node by its id or its name.
func (o *owner) node(ctx context.Context, ref string) (orchestration.Node, error) {
	nodes, err := o.svc.ListNodes(ctx)
	if err != nil {
		return orchestration.Node{}, err
	}

	for _, n := range nodes {
		if n.ID == ref || n.Name == ref {
			return n, nil
		}
	}

	return orchestration.Node{}, fmt.Errorf("%w: node %s", orchestration.ErrNotFound, ref)
}

// system is one line about a node's machine; empty until the node has said hello with it.
func system(s orchestration.SystemInfo) string {
	if s.OS == "" {
		return ""
	}

	const gib = 1 << 30

	return fmt.Sprintf("%s/%s, %d CPUs, %d GiB memory, %d GiB disk, node %s", s.OS, s.Arch, s.CPUs,
		s.MemoryBytes/gib, s.DiskBytes/gib, s.DaemonVersion)
}

// device is the device a node said it holds and whether it can run it now (issue #417); empty for none.
func device(n orchestration.Node) string {
	switch {
	case n.Device == "":
		return ""
	case n.KVM:
		return n.Device + " device, kvm"
	default:
		return n.Device + " device, no kvm"
	}
}

func runtimes(rs []orchestration.RuntimeInfo) string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Runtime+" "+r.Version)
	}

	return strings.Join(out, ", ")
}

func (o *owner) tokens(ctx context.Context, args []string) error {
	switch {
	case len(args) >= 2 && args[0] == "add":
		fs := flag.NewFlagSet("tokens add", flag.ContinueOnError)
		kind := fs.String("kind", string(bearertoken.Owner), "owner (everything) or coordinator (its own Runs)")

		if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 0 {
			return fmt.Errorf("%w: tokens add <name> [--kind owner|coordinator]", ErrUsage)
		}

		t, secret, err := o.svc.AddToken(ctx, args[1], bearertoken.Kind(*kind))
		if err != nil {
			return err
		}

		o.printf("token %s (%s, %s)\n", t.Name, t.ID, t.Kind)
		o.printf("shown only now; put it in a file for `hypomnema login --token-file` and nowhere else:\n%s\n", secret)

		return nil
	case len(args) == 1 && args[0] == "list":
		tokens, err := o.svc.ListTokens(ctx)
		if err != nil {
			return err
		}

		for _, t := range tokens {
			state := "active"
			if t.RevokedAt != nil {
				state = "revoked " + t.RevokedAt.Format(time.RFC3339)
			}

			o.printf("%s\t%s\t%s\t%s\n", t.ID, t.Name, t.Kind, state)
		}

		return nil
	case len(args) == 2 && args[0] == "revoke":
		if err := o.svc.RevokeToken(ctx, args[1]); err != nil {
			return err
		}

		o.printf("token %s revoked\n", args[1])

		return nil
	default:
		return ErrUsage
	}
}
