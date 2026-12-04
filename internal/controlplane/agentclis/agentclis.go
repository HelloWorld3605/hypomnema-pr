// Package agentclis names the agent CLIs every node that keeps its own copies installs (issue #919): one release of
// Claude Code, Codex, omp, opencode and agy for the nodes, plus pi for the control plane's own host (issue #1813),
// found by an hourly lookup of each vendor's latest stable release, or the version the owner fixed.
//
// The fleet's switch is off until the owner turns it on: until then every node is told what it was before, omp and
// opencode at this release's pins (agenttool.Runtimes) and no Claude Code or Codex. A node that does not say it keeps
// its own copies (nodeproto.HelloRequest.ManagedCLIs) is always told only those pins, as it knows neither Claude
// Code, Codex, SHA-512 nor a whole package.
//
// After Orca's managed runtimes (github.com/stablyai/orca at 4b75a7e070, MIT; src/main/node-runtime,
// managed-runtime-latest-release.ts: a lookup at most hourly whose failure keeps the last answer;
// github-latest-release.ts; claude-managed-runtime.ts, codex-managed-runtime.ts, omp-managed-runtime.ts,
// grok-managed-runtime.ts for npm). Orca runs on one machine; naming one release for many nodes, keeping the last
// good answer across restarts and a fixed version the owner goes back to are this package's (the design of #919).
package agentclis

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The CLIs managed by the fleet. Claude, Codex, omp, opencode and agy run on nodes (agy runs the model gateway's
// Antigravity turns, issue #1867); pi runs the coordinator's Bots on the control plane's host (issue #1813).
const (
	Claude   = "claude"
	Codex    = "codex"
	Omp      = "omp"
	Opencode = "opencode"
	Agy      = "agy"
	Pi       = "pi"

	// hostSystem is the platform-independent file key for CLIs that run on the control plane host (pi).
	hostSystem = "any"
)

// Names are the CLIs the fleet keeps, in display order.
func Names() []string { return []string{Claude, Codex, Omp, Opencode, Agy, Pi} }

var (
	// ErrInvalid is a choice this package refuses.
	ErrInvalid = errors.New("invalid")
	// ErrNotFound is a CLI that is not managed by the fleet.
	ErrNotFound = errors.New("not found")
)

const (
	// lookupEvery is how often a CLI's latest release is looked up (Orca's REFRESH_MS).
	lookupEvery = time.Hour
	// lookupTimeout bounds one CLI's lookup (Orca's LOOKUP_DEADLINE_MS).
	lookupTimeout = time.Minute
	// checkEvery is how often the loop checks for a lookup that is due: one is due an hour after the last, also
	// across a restart.
	checkEvery = 5 * time.Minute
)

// Endpoints are where releases are looked up; an empty one is the vendor's own.
type Endpoints struct {
	// Claude is Claude Code's release folder: <Claude>/latest, <Claude>/<version>/manifest.json.
	Claude string
	// GitHubAPI is GitHub's REST API, for Codex's and omp's releases.
	GitHubAPI string
	// NPM is npm's registry, for opencode's packages.
	NPM string
	// Agy is the Antigravity CLI's release server: <Agy>/manifests/<platform>.json, as its installer reads it.
	Agy string
}

func (e Endpoints) withDefaults() Endpoints {
	if e.Claude == "" {
		e.Claude = "https://downloads.claude.ai/claude-code-releases"
	}

	if e.GitHubAPI == "" {
		e.GitHubAPI = "https://api.github.com"
	}

	if e.NPM == "" {
		e.NPM = "https://registry.npmjs.org"
	}

	if e.Agy == "" {
		e.Agy = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app"
	}

	return e
}

// Config is what a Service needs.
type Config struct {
	DB *sql.DB
	// Now is the clock; nil is the wall clock.
	Now func() time.Time
	// Client looks releases up; nil is http.DefaultClient.
	Client    *http.Client
	Endpoints Endpoints
	// LookupTimeout bounds one CLI's lookup; zero is a minute.
	LookupTimeout time.Duration
	Logger        *slog.Logger
}

// Service keeps the fleet's agent CLIs.
type Service struct {
	db       *sql.DB
	now      func() time.Time
	client   *http.Client
	ends     Endpoints
	timeout  time.Duration
	logger   *slog.Logger
	lookups  map[string]lookup
	lookupMu sync.Mutex

	// passed are the releases already marked as used by a node, so that a heartbeat writes nothing for them.
	passedMu sync.Mutex
	passed   map[[2]string]bool
}

// New returns a Service over the database.
func New(cfg Config) *Service {
	s := &Service{
		db: cfg.DB, now: cfg.Now, client: cfg.Client, ends: cfg.Endpoints.withDefaults(),
		timeout: cfg.LookupTimeout, logger: cfg.Logger, passed: map[[2]string]bool{},
	}

	if s.now == nil {
		s.now = time.Now
	}

	if s.client == nil {
		s.client = http.DefaultClient
	}

	if s.timeout <= 0 {
		s.timeout = lookupTimeout
	}

	if s.logger == nil {
		s.logger = slog.New(slog.DiscardHandler)
	}

	s.lookups = map[string]lookup{
		Claude: s.claude, Codex: s.codex, Omp: s.omp, Opencode: s.opencode, Agy: s.agy, Pi: s.pi,
	}

	return s
}

// File is a release's file for one system, as a node is told it (nodeproto.Tool).
type File struct {
	URL      string   `json:"url"`
	SHA256   string   `json:"sha256,omitempty"`
	SHA512   string   `json:"sha512,omitempty"`
	Binary   string   `json:"binary"`
	Size     int64    `json:"size,omitempty"`
	Whole    bool     `json:"whole,omitempty"`
	Requires []string `json:"requires,omitempty"`
}

// Release is a version of a CLI and its files, by system ("linux/amd64").
type Release struct {
	Version string
	Files   map[string]File
}

// Fleet is what the owner sees and sets.
type Fleet struct {
	// On says the fleet follows the CLIs' releases; off, nodes are told this release's pins only.
	On   bool
	CLIs []CLI
}

// CLI is one CLI's choice, lookup and target.
type CLI struct {
	Name string
	// Fixed is the version the owner fixed; empty for Automatic, the latest.
	Fixed string
	// Retry counts a person's retries; it only grows.
	Retry int
	// Latest is the last release a lookup found; LookedAt when the last lookup ran, and LookupError why it failed.
	Latest      string
	LookedAt    time.Time
	LookupError string
	// Target is the version a node that keeps its own copies is told now; empty when none is named, and the node
	// keeps what it has.
	Target string
	// Downloads are the target's file sizes by system, for what an update would fetch.
	Downloads map[string]int64
	// Passed are the versions a node used, newest first: those the owner may fix.
	Passed []string
}

// HostTarget is a host-local CLI's release that the control plane installs on its own machine (issue #1813).
type HostTarget struct {
	// On says the fleet's automatic updates are enabled; false keeps this release's pin.
	On      bool
	Version string
	URL     string
	SHA512  string
	Size    int64
	Retry   int
}

// KeepPins records this release's own pins of omp, opencode and pi as releases, so that the owner may fix a CLI at
// one once a machine used it. A pin already recorded is left as it is.
func (s *Service) KeepPins(ctx context.Context) error {
	q := store.New(s.db)

	for _, d := range agenttool.Runtimes() {
		files := map[string]File{}

		for system, r := range d.Releases {
			files[system] = File{URL: r.URL, SHA256: r.SHA256, Binary: r.Binary, Size: r.Size}
		}

		raw, err := json.Marshal(files)
		if err != nil {
			return err
		}

		if err := q.KeepAgentCLIPin(ctx, store.KeepAgentCLIPinParams{
			Cli: d.Name, Version: d.Version, Files: string(raw), Now: s.now().UnixMilli(),
		}); err != nil {
			return fmt.Errorf("keeping the pin of %s: %w", d.Name, err)
		}
	}

	if piVer := coordinator.PiPinVersion(); piVer != "" {
		if err := q.KeepAgentCLIPin(ctx, store.KeepAgentCLIPinParams{
			Cli: Pi, Version: piVer, Files: "{}", Now: s.now().UnixMilli(),
		}); err != nil {
			return fmt.Errorf("keeping the pin of %s: %w", Pi, err)
		}
	}

	return nil
}

// Tools are the agent CLIs a node of this system is told to have. managed says the node keeps its own copies.
func (s *Service) Tools(ctx context.Context, os, arch string, managed bool) []nodeproto.Tool {
	pins := agenttool.RuntimeTools(os, arch)
	if !managed {
		return pins
	}

	q := store.New(s.db)

	on, err := q.FleetOn(ctx)
	if err == nil && on == 0 {
		return s.withRetries(ctx, q, pins)
	}

	var targets []store.AgentCLITargetsRow
	if err == nil {
		targets, err = q.AgentCLITargets(ctx)
	}

	if err != nil {
		// A database that cannot be read names what this release pins: no node is moved by an error.
		s.logger.WarnContext(ctx, "reading the fleet's agent CLIs", slog.String("event", "agentclis.read_failed"),
			slog.String("error", err.Error()))

		return pins
	}

	system := os + "/" + arch
	out := make([]nodeproto.Tool, 0, len(targets))

	for _, name := range Names() {
		if name == Pi {
			continue // pi runs on the control plane's host, never on a node (issue #1813).
		}

		i := slices.IndexFunc(targets, func(t store.AgentCLITargetsRow) bool { return t.Name == name })
		if i < 0 {
			continue
		}

		target := targets[i]

		if tool, ok := targetTool(target, system); ok {
			out = append(out, tool)

			continue
		}

		if j := slices.IndexFunc(pins, func(t nodeproto.Tool) bool { return t.Name == name }); j >= 0 {
			pin := pins[j]
			pin.Retry = int(target.Retry)
			out = append(out, pin)
		}
	}

	return out
}

// withRetries gives a node that keeps its own copies each pin with its CLI's count of retries, also while off: the
// count a node is told for a release only grows (#1591), and turning updates off names the release a CLI may have
// been held at with the count it had. A count that cannot be read leaves the pins as they are.
func (s *Service) withRetries(ctx context.Context, q *store.Queries, pins []nodeproto.Tool) []nodeproto.Tool {
	rows, err := q.ListAgentCLIs(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "reading the agent CLIs' retries", slog.String("event", "agentclis.read_failed"),
			slog.String("error", err.Error()))

		return pins
	}

	out := slices.Clone(pins)

	for i, pin := range out {
		if j := slices.IndexFunc(rows, func(r store.ListAgentCLIsRow) bool { return r.Name == pin.Name }); j >= 0 {
			out[i].Retry = int(rows[j].Retry)
		}
	}

	return out
}

// targetTool is a CLI's target release's file for a system.
func targetTool(target store.AgentCLITargetsRow, system string) (nodeproto.Tool, bool) {
	if !target.Version.Valid || !target.Files.Valid {
		return nodeproto.Tool{}, false
	}

	var files map[string]File
	if err := json.Unmarshal([]byte(target.Files.String), &files); err != nil {
		return nodeproto.Tool{}, false
	}

	f, ok := files[system]
	if !ok {
		return nodeproto.Tool{}, false
	}

	return nodeproto.Tool{
		Name: target.Name, Version: target.Version.String, URL: f.URL, SHA256: f.SHA256, SHA512: f.SHA512,
		Binary: f.Binary, Size: f.Size, Whole: f.Whole, Requires: f.Requires, Retry: int(target.Retry),
	}, true
}

// PiTarget returns the pi release the control plane host should have installed (issue #1813).
// When the fleet switch is off or before a lookup has answered, it returns this release's pinned version.
func (s *Service) PiTarget(ctx context.Context) (HostTarget, error) {
	q := store.New(s.db)

	on, err := q.FleetOn(ctx)
	if err != nil {
		return HostTarget{}, fmt.Errorf("reading the fleet's switch: %w", err)
	}

	targets, err := q.AgentCLITargets(ctx)
	if err != nil {
		return HostTarget{}, fmt.Errorf("reading the agent CLIs' targets: %w", err)
	}

	pin := coordinator.PiPinVersion()

	i := slices.IndexFunc(targets, func(t store.AgentCLITargetsRow) bool { return t.Name == Pi })
	if i < 0 {
		return HostTarget{On: on == 1, Version: pin}, nil
	}

	t := targets[i]
	out := HostTarget{On: on == 1, Version: pin, Retry: int(t.Retry)}

	if !out.On || !t.Version.Valid || !t.Files.Valid {
		return out, nil
	}

	var files map[string]File
	if err := json.Unmarshal([]byte(t.Files.String), &files); err != nil {
		return HostTarget{}, fmt.Errorf("reading pi's release files: %w", err)
	}

	out.Version = t.Version.String
	if f, ok := files[hostSystem]; ok {
		out.URL, out.SHA512, out.Size = f.URL, f.SHA512, f.Size
	}

	return out, nil
}

// RecordHostPassed records that the control plane host successfully installed and verified a release of a host CLI.
func (s *Service) RecordHostPassed(ctx context.Context, name, version string) {
	s.Passed(ctx, []nodeproto.ToolState{{Name: name, Version: version}})
}

// Passed records the releases a node that keeps its own copies uses: each passed its checks there (the node's
// version in use, nodeproto.ToolState.Version). The owner may fix a CLI only at such a version.
func (s *Service) Passed(ctx context.Context, states []nodeproto.ToolState) {
	q := store.New(s.db)

	for _, st := range states {
		if !slices.Contains(Names(), st.Name) || st.Version == "" {
			continue
		}

		key := [2]string{st.Name, st.Version}

		s.passedMu.Lock()
		known := s.passed[key]
		s.passedMu.Unlock()

		if known {
			continue
		}

		if err := q.AgentCLIPassed(ctx, store.AgentCLIPassedParams{
			Now: s.now().UnixMilli(), Cli: st.Name, Version: st.Version,
		}); err != nil {
			s.logger.WarnContext(ctx, "recording a release a node used", slog.String("event", "agentclis.pass_failed"),
				slog.String("cli", st.Name), slog.String("error", err.Error()))

			continue
		}

		s.passedMu.Lock()
		s.passed[key] = true
		s.passedMu.Unlock()
	}
}

// SetOn turns the fleet's updates on or off. Off, nodes are told this release's pins again: Claude Code and Codex
// are no longer named, and each node keeps the copy it has.
func (s *Service) SetOn(ctx context.Context, on bool) error {
	var enabled int64
	if on {
		enabled = 1
	}

	return store.New(s.db).SetFleetOn(ctx, store.SetFleetOnParams{Enabled: enabled, Now: s.now().UnixMilli()})
}

// Choose fixes a CLI at a version a node used before, or with "" goes back to Automatic, the latest release.
func (s *Service) Choose(ctx context.Context, name, version string) error {
	if !slices.Contains(Names(), name) {
		return fmt.Errorf("%w: %q is not one of the agent CLIs %v", ErrNotFound, name, Names())
	}

	q := store.New(s.db)
	fixed := sql.NullString{String: version, Valid: version != ""}

	if fixed.Valid {
		r, err := q.GetAgentCLIRelease(ctx, store.GetAgentCLIReleaseParams{Cli: name, Version: version})
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !r.PassedAt.Valid) {
			return fmt.Errorf("%w: no node has used %s %s, so it cannot be fixed; one that did: %v", ErrInvalid,
				name, version, s.passedOf(ctx, name))
		}

		if err != nil {
			return err
		}
	}

	_, err := q.SetAgentCLIFixed(ctx, store.SetAgentCLIFixedParams{
		FixedVersion: fixed, Now: s.now().UnixMilli(), Name: name,
	})

	return err
}

func (s *Service) passedOf(ctx context.Context, name string) []string {
	f, err := s.Fleet(ctx)
	if err != nil {
		return nil
	}

	for _, c := range f.CLIs {
		if c.Name == name {
			return c.Passed
		}
	}

	return nil
}

// Retry asks every node to try a CLI's release again, also one it gave up on after its tries.
func (s *Service) Retry(ctx context.Context, name string) error {
	n, err := store.New(s.db).RaiseAgentCLIRetry(ctx, store.RaiseAgentCLIRetryParams{
		Now: s.now().UnixMilli(), Name: name,
	})
	if err == nil && n == 0 {
		err = fmt.Errorf("%w: %q is not one of the agent CLIs %v", ErrNotFound, name, Names())
	}

	return err
}

// Fleet is the switch and each CLI's choice, lookup and target.
func (s *Service) Fleet(ctx context.Context) (Fleet, error) {
	q := store.New(s.db)

	on, err := q.FleetOn(ctx)
	if err != nil {
		return Fleet{}, fmt.Errorf("reading the fleet's switch: %w", err)
	}

	rows, err := q.ListAgentCLIs(ctx)
	if err != nil {
		return Fleet{}, fmt.Errorf("reading the agent CLIs: %w", err)
	}

	releases, err := q.ListAgentCLIReleases(ctx)
	if err != nil {
		return Fleet{}, fmt.Errorf("reading the agent CLIs' releases: %w", err)
	}

	f := Fleet{On: on == 1}

	for _, name := range Names() {
		i := slices.IndexFunc(rows, func(r store.ListAgentCLIsRow) bool { return r.Name == name })
		if i < 0 {
			continue
		}

		r := rows[i]
		c := CLI{
			Name: name, Fixed: r.FixedVersion.String, Retry: int(r.Retry), Latest: r.Latest.String,
			LookupError: r.LookupError.String,
		}

		if r.LookedAt.Valid {
			c.LookedAt = time.UnixMilli(r.LookedAt.Int64).UTC()
		}

		target := c.Fixed
		if target == "" {
			target = c.Latest
		}

		for _, rel := range releases {
			if rel.Cli != name {
				continue
			}

			if rel.PassedAt.Valid {
				c.Passed = append(c.Passed, rel.Version)
			}

			if rel.Version == target && f.On {
				c.Target, c.Downloads = target, sizes(rel.Files)
			}
		}

		if c.Target == "" {
			// The pin: while off nothing is downloaded, as the machines have it already.
			var pinSizes map[string]int64

			c.Target, pinSizes = pinOf(name)
			if f.On {
				c.Downloads = pinSizes
			}
		}

		f.CLIs = append(f.CLIs, c)
	}

	return f, nil
}

// pinOf is the version this release pins a CLI at, with its sizes: what a node is told when no release is named.
func pinOf(name string) (string, map[string]int64) {
	for _, d := range agenttool.Runtimes() {
		if d.Name != name {
			continue
		}

		out := map[string]int64{}
		for system, r := range d.Releases {
			out[system] = r.Size
		}

		return d.Version, out
	}

	if name == Pi {
		return coordinator.PiPinVersion(), nil
	}

	return "", nil
}

func sizes(raw string) map[string]int64 {
	var files map[string]File
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		return nil
	}

	out := make(map[string]int64, len(files))
	for system, f := range files {
		out[system] = f.Size
	}

	return out
}

// Systems are a CLI's downloads' systems, sorted.
func (c CLI) Systems() []string {
	out := make([]string, 0, len(c.Downloads))
	for system := range c.Downloads {
		out = append(out, system)
	}

	sort.Strings(out)

	return out
}
