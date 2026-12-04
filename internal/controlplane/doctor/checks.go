package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/selfupdate"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const (
	defaultSudoersPath = "/etc/sudoers.d/hypomnema-coordinator"

	diskWarnBytes uint64 = 10 * 1_000_000_000
	diskFailBytes uint64 = 2 * 1_000_000_000
	bytesPerGB           = 1_000_000_000
)

func okCheck(section, id, msg string) Check {
	return Check{ID: id, Section: section, Status: StatusOK, Message: msg}
}

func warnCheck(section, id, msg, fix string) Check {
	return Check{ID: id, Section: section, Status: StatusWarn, Message: msg, Fix: fix}
}

func failCheck(section, id, msg, fix string) Check {
	return Check{ID: id, Section: section, Status: StatusFail, Message: msg, Fix: fix}
}

func controlPlaneChecks(ctx context.Context, opts Options) []Check {
	const sec = "controlplane"

	checks := []Check{
		okCheck(sec, "controlplane.version", fmt.Sprintf("control plane binary %s", opts.Version)),
		checkReadyz(ctx, opts),
		checkControlSocket(ctx, opts),
		checkDisk(opts),
	}

	return checks
}

func localHTTPURL(addr, path string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr + path
	}

	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	return "http://" + net.JoinHostPort(host, port) + path
}

func checkReadyz(ctx context.Context, opts Options) Check {
	const (
		sec = "controlplane"
		id  = "controlplane.ready"
		fix = "systemctl status hypomnema-cp.service"
	)

	if opts.HTTPAddr == "" {
		return warnCheck(sec, id, "HTTP address not configured", "set HYPOMNEMA_HTTP_ADDR")
	}

	pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
	defer cancel()

	url := localHTTPURL(opts.HTTPAddr, platform.PathReady)

	req, err := http.NewRequestWithContext(pctx, http.MethodGet, url, nil)
	if err != nil {
		return failCheck(sec, id, fmt.Sprintf("invalid readiness URL %s: %v", url, err), fix)
	}

	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return failCheck(sec, id, fmt.Sprintf("%s unreachable: %v", url, err), fix)
	}
	defer resp.Body.Close() //nolint:errcheck // Body drained/closed on probe exit.

	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
		return okCheck(sec, id, fmt.Sprintf("readiness probe %s answered %d", url, resp.StatusCode))
	}

	return failCheck(sec, id, fmt.Sprintf("readiness probe %s answered %d", url, resp.StatusCode), fix)
}

func checkControlSocket(ctx context.Context, opts Options) Check {
	const (
		sec = "controlplane"
		id  = "controlplane.socket"
		fix = "check hypomnema serve is running as this user"
	)

	if opts.ControlSocketPath == "" {
		return warnCheck(sec, id, "control socket path not configured", fix)
	}

	pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
	defer cancel()

	client := &http.Client{
		Timeout: opts.CheckTimeout,
		Transport: &http.Transport{
			DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer

				return d.DialContext(dctx, "unix", opts.ControlSocketPath)
			},
		},
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(pctx, http.MethodGet, "http://control"+selfupdate.PathTurns, nil)
	if err != nil {
		return warnCheck(sec, id, fmt.Sprintf("control socket request error: %v", err), fix)
	}

	resp, err := client.Do(req)
	if err != nil {
		return warnCheck(sec, id, fmt.Sprintf("control socket %s unreachable: %v", opts.ControlSocketPath, err), fix)
	}
	defer resp.Body.Close() //nolint:errcheck // Body closed on probe exit.

	if resp.StatusCode != http.StatusOK {
		return warnCheck(sec, id, fmt.Sprintf("control socket answered HTTP %d", resp.StatusCode), fix)
	}

	var turns selfupdate.Turns
	if err := json.NewDecoder(resp.Body).Decode(&turns); err != nil {
		return warnCheck(sec, id, fmt.Sprintf("control socket returned unreadable JSON: %v", err), fix)
	}

	return okCheck(sec, id, fmt.Sprintf("control socket active (%d active chats, %d tool calls, %d renders)",
		len(turns.Chats), turns.ToolCalls, turns.Renders))
}

func checkDisk(opts Options) Check {
	const (
		sec = "controlplane"
		id  = "controlplane.disk"
		fix = "free disk space on the data volume"
	)

	if opts.DataDir == "" {
		return warnCheck(sec, id, "data directory not configured", "set HYPOMNEMA_DATABASE_PATH")
	}

	free, err := opts.FreeBytes(opts.DataDir)
	if err != nil {
		return warnCheck(sec, id, fmt.Sprintf("could not read free disk for %s: %v", opts.DataDir, err), "")
	}

	gb := free / bytesPerGB
	msg := fmt.Sprintf("%d GB free on %s", gb, opts.DataDir)

	if free < diskFailBytes {
		return failCheck(sec, id, msg+" (below 2 GB floor)", fix)
	}

	if free < diskWarnBytes {
		return warnCheck(sec, id, msg+" (below 10 GB warning threshold)", fix)
	}

	return okCheck(sec, id, msg)
}

func databaseChecks(ctx context.Context, opts Options) []Check {
	const sec = "database"

	var dbCheck Check

	if opts.DBReady == nil {
		dbCheck = failCheck(sec, "database.ready", "database check not configured", "set HYPOMNEMA_DATABASE_PATH")
	} else {
		pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
		err := opts.DBReady(pctx)

		cancel()

		if err != nil {
			dbCheck = failCheck(sec, "database.ready", fmt.Sprintf("database not ready: %v", err), "hypomnema migrate")
		} else {
			dbCheck = okCheck(sec, "database.ready", "database readable and schema current")
		}
	}

	var vaultCheck Check
	if opts.VaultConfigured {
		vaultCheck = okCheck(sec, "database.vault", "vault root keyring configured")
	} else {
		vaultCheck = warnCheck(sec, "database.vault", "vault root keyring not configured",
			"set HYPOMNEMA_VAULT_KEYS (see hypomnema secrets keygen)")
	}

	return []Check{dbCheck, vaultCheck}
}

func coordinatorChecks(ctx context.Context, opts Options) []Check {
	const sec = "coordinator"

	var syncCheck Check

	if opts.CoordinatorSync == nil {
		syncCheck = warnCheck(sec, "coordinator.sync", "coordinator sync check unavailable", "")
	} else {
		pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
		st, err := opts.CoordinatorSync(pctx)

		cancel()

		syncCheck = evaluateCoordinatorSync(st, err, opts)
	}

	pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
	sudoCheck := opts.CheckSudoers(pctx, opts.SudoersPath)

	cancel()

	return []Check{syncCheck, sudoCheck}
}

func evaluateCoordinatorSync(st coordinatorsync.Status, err error, opts Options) Check {
	const (
		sec = "coordinator"
		id  = "coordinator.sync"
	)

	if err != nil {
		return warnCheck(sec, id, fmt.Sprintf("could not inspect coordinator sync: %v", err), "")
	}

	fix := st.FixCommand
	if fix == "" {
		fix = "sudo /usr/local/bin/hypomnema update coordinator"
	}

	if st.PiError != "" {
		return failCheck(sec, id, fmt.Sprintf("pi sync failed (installed %s, wanted %s): %s",
			orNone(st.PiInstalled), orNone(st.PiWanted), st.PiError), fix)
	}

	if st.PiInstalled == "" {
		piDir := filepath.Join(opts.CoordinatorHome, "pi")
		if _, statErr := opts.Stat(piDir); errors.Is(statErr, fs.ErrPermission) {
			return warnCheck(sec, id,
				fmt.Sprintf("cannot inspect pi under %s without root", opts.CoordinatorHome),
				"run doctor as root or coordinator to inspect pi")
		}

		return failCheck(sec, id, "pi is not installed", fix)
	}

	var issues []string
	if st.PiWanted != "" && st.PiInstalled != st.PiWanted {
		issues = append(issues, fmt.Sprintf("pi %s != wanted %s", st.PiInstalled, st.PiWanted))
	}

	if len(st.OutOfDateFiles) > 0 {
		issues = append(issues, fmt.Sprintf("%d out-of-date file(s): %s",
			len(st.OutOfDateFiles), strings.Join(st.OutOfDateFiles, ", ")))
	}

	if len(issues) > 0 {
		return warnCheck(sec, id, "coordinator drift: "+strings.Join(issues, "; "), fix)
	}

	return okCheck(sec, id, fmt.Sprintf("pi %s and all coordinator files current", st.PiInstalled))
}

func toolsChecks(opts Options) []Check {
	const (
		sec = "tools"
		id  = "tools.catalog"
	)

	if opts.ToolsDir == "" {
		return []Check{warnCheck(sec, id, "coordinator tools directory not configured", "")}
	}

	fix := fmt.Sprintf("sudo -u coordinator -H /usr/local/bin/hypomnema tool install --dir %s", opts.ToolsDir)

	var (
		total   int
		missing []string
		unseen  bool
	)

	defs := append(agenttool.Catalog(), agenttool.UV())
	for _, def := range defs {
		if _, ok := def.For(opts.GOOS, opts.GOARCH); !ok {
			continue
		}

		total++

		path := agenttool.ToolPath(opts.ToolsDir, def.Name, def.Version)
		if _, err := opts.Stat(path); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				unseen = true
			}

			missing = append(missing, fmt.Sprintf("%s@%s", def.Name, def.Version))
		}
	}

	if len(missing) == 0 {
		return []Check{okCheck(sec, id, fmt.Sprintf("all %d pinned coordinator tools installed in %s", total, opts.ToolsDir))}
	}

	if unseen {
		return []Check{warnCheck(sec, id,
			fmt.Sprintf("could not inspect %d/%d tools in %s (permission denied)", len(missing), total, opts.ToolsDir),
			"run doctor as root or coordinator to inspect tools, or "+fix)}
	}

	return []Check{warnCheck(sec, id,
		fmt.Sprintf("%d/%d pinned tools missing in %s: %s", len(missing), total, opts.ToolsDir, strings.Join(missing, ", ")),
		fix)}
}

func nodesChecks(ctx context.Context, opts Options) []Check {
	const sec = "nodes"

	var checks []Check

	var nodes []orchestration.Node

	if opts.ListNodes == nil {
		checks = append(checks, warnCheck(sec, "nodes.fleet", "node fleet check skipped (database unavailable)", ""))
	} else {
		pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
		var err error
		nodes, err = opts.ListNodes(pctx)

		cancel()

		checks = append(checks, evaluateNodesFleet(nodes, err, opts.Version))
	}

	if opts.AgentCLIsFleet == nil {
		checks = append(checks, warnCheck(sec, "nodes.clis", "agent CLIs check skipped (database unavailable)", ""))
	} else {
		pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
		fleet, err := opts.AgentCLIsFleet(pctx)

		cancel()

		checks = append(checks, evaluateAgentCLIs(fleet, nodes, err))
	}

	return checks
}

func evaluateNodesFleet(nodes []orchestration.Node, err error, cpVersion string) Check {
	const (
		sec = "nodes"
		id  = "nodes.fleet"
	)

	if err != nil {
		return warnCheck(sec, id, fmt.Sprintf("could not list nodes: %v", err), "")
	}

	if len(nodes) == 0 {
		return okCheck(sec, id, "no nodes registered")
	}

	var (
		total     int
		connected int
		offline   []string
		skewed    []string
	)

	for _, n := range nodes {
		if n.Status == orchestration.NodeDeleted {
			continue
		}

		total++

		if n.Connected {
			connected++
			if cpVersion != "" && cpVersion != "dev" &&
				n.System.DaemonVersion != "" && n.System.DaemonVersion != cpVersion {
				skewed = append(skewed, fmt.Sprintf("%s (%s)", n.Name, n.System.DaemonVersion))
			}
		} else if n.Status == orchestration.NodeActive {
			offline = append(offline, n.Name)
		}
	}

	if total == 0 {
		return okCheck(sec, id, "no nodes registered")
	}

	if len(offline) > 0 {
		return warnCheck(sec, id,
			fmt.Sprintf("%d/%d nodes connected; offline active node(s): %s", connected, total, strings.Join(offline, ", ")),
			fmt.Sprintf("check hypomnema-node service on %s", offline[0]))
	}

	if len(skewed) > 0 {
		return warnCheck(sec, id,
			fmt.Sprintf("%d/%d nodes connected; daemon version differs from %s: %s",
				connected, total, cpVersion, strings.Join(skewed, ", ")),
			"wait for node auto-update or restart hypomnema-node")
	}

	return okCheck(sec, id, fmt.Sprintf("%d/%d nodes connected and current", connected, total))
}

func evaluateAgentCLIs(fleet agentclis.Fleet, nodes []orchestration.Node, err error) Check {
	const (
		sec = "nodes"
		id  = "nodes.clis"
	)

	if err != nil {
		return warnCheck(sec, id, fmt.Sprintf("could not read agent CLIs state: %v", err), "")
	}

	var (
		lookupErrs []string
		nodeErrs   []string
		firstCLI   string
	)

	for _, c := range fleet.CLIs {
		if c.LookupError != "" {
			if firstCLI == "" {
				firstCLI = c.Name
			}

			lookupErrs = append(lookupErrs, fmt.Sprintf("%s: %s", c.Name, c.LookupError))
		}
	}

	for _, n := range nodes {
		if n.Status == orchestration.NodeDeleted {
			continue
		}

		for _, t := range n.Tools {
			if t.Error != "" {
				if firstCLI == "" {
					firstCLI = t.Name
				}

				nodeErrs = append(nodeErrs, fmt.Sprintf("%s/%s: %s", n.Name, t.Name, t.Error))
			}
		}
	}

	mode := "off"
	if fleet.On {
		mode = "on"
	}

	if len(lookupErrs) > 0 || len(nodeErrs) > 0 {
		var parts []string
		if len(lookupErrs) > 0 {
			parts = append(parts, "lookup errors: "+strings.Join(lookupErrs, "; "))
		}

		if len(nodeErrs) > 0 {
			parts = append(parts, "node errors: "+strings.Join(nodeErrs, "; "))
		}

		fix := "hypomnema nodes clis"
		if firstCLI != "" {
			fix = "hypomnema nodes clis retry " + firstCLI
		}

		return warnCheck(sec, id,
			fmt.Sprintf("agent CLIs (%s): %s", mode, strings.Join(parts, "; ")), fix)
	}

	return okCheck(sec, id, fmt.Sprintf("agent CLIs auto-update %s (%d tracked, no errors)", mode, len(fleet.CLIs)))
}

func connectionsChecks(ctx context.Context, opts Options) []Check {
	const (
		sec = "connections"
		id  = "connections.health"
	)

	if opts.ListConnections == nil {
		return []Check{warnCheck(sec, id, "connections check skipped (database unavailable)", "")}
	}

	pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
	conns, err := opts.ListConnections(pctx)

	cancel()

	if err != nil {
		return []Check{warnCheck(sec, id, fmt.Sprintf("could not list connections: %v", err), "")}
	}

	if len(conns) == 0 {
		return []Check{okCheck(sec, id, "no connections configured")}
	}

	var secrets map[string]vault.Secret

	if opts.ListSecrets != nil {
		sctx, scancel := context.WithTimeout(ctx, opts.CheckTimeout)
		list, serr := opts.ListSecrets(sctx)

		scancel()

		if serr == nil {
			secrets = make(map[string]vault.Secret, len(list))
			for _, s := range list {
				secrets[s.Name] = s
			}
		}
	}

	var problems []string
	var firstConn string

	for _, c := range conns {
		ref := fmt.Sprintf("%s:%s", c.Integration, c.Label)
		if c.SignInFailed {
			if firstConn == "" {
				firstConn = ref
			}

			problems = append(problems, ref+" (sign-in failed)")

			continue
		}

		if c.Secret != "" && secrets != nil {
			s, ok := secrets[c.Secret]
			if !ok {
				if firstConn == "" {
					firstConn = ref
				}

				problems = append(problems, ref+" (vault secret missing)")
			} else if s.KeyMissing || s.LoginRequired {
				if firstConn == "" {
					firstConn = ref
				}

				reason := "login required"
				if s.KeyMissing {
					reason = "root key missing"
				}

				problems = append(problems, fmt.Sprintf("%s (%s)", ref, reason))
			}
		}
	}

	if len(problems) > 0 {
		return []Check{warnCheck(sec, id,
			fmt.Sprintf("%d/%d connection(s) need attention: %s", len(problems), len(conns), strings.Join(problems, ", ")),
			fmt.Sprintf("re-authorize %s in Settings > Integrations", firstConn))}
	}

	return []Check{okCheck(sec, id, fmt.Sprintf("%d connection(s) healthy", len(conns)))}
}

func alertingChecks(ctx context.Context, opts Options) []Check {
	const (
		sec = "alerting"
		id  = "alerting.open"
		fix = "hypomnema alerting findings"
	)

	if opts.ListOpenAlerts == nil {
		return []Check{warnCheck(sec, id, "alerting check skipped (database unavailable)", "")}
	}

	pctx, cancel := context.WithTimeout(ctx, opts.CheckTimeout)
	open, err := opts.ListOpenAlerts(pctx)

	cancel()

	if err != nil {
		return []Check{warnCheck(sec, id, fmt.Sprintf("could not list open alerts: %v", err), "")}
	}

	if len(open) == 0 {
		return []Check{okCheck(sec, id, "no open alerts")}
	}

	var critical, warning int

	for _, f := range open {
		switch f.Severity {
		case alertingstore.SeverityCritical:
			critical++
		case alertingstore.SeverityWarning:
			warning++
		case alertingstore.SeverityInfo:
		}
	}

	if critical > 0 {
		return []Check{failCheck(sec, id,
			fmt.Sprintf("%d open alert(s) (%d critical, %d warning)", len(open), critical, warning), fix)}
	}

	return []Check{warnCheck(sec, id,
		fmt.Sprintf("%d open alert(s) (%d warning)", len(open), warning), fix)}
}

func orNone(v string) string {
	if v == "" {
		return "none"
	}

	return v
}
