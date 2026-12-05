package profilestore

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// DefaultRoleRouting is the role routing until the owner applies one.
//
//go:embed role_routing.yaml
var DefaultRoleRouting string

// Roles are the profiles a Task's kind routes, by role routing, to a chain of runtimes and models.
var Roles = []string{"implementer", "architect", "explorer", "reviewer"}

// TaskKinds are the Task kinds role routing defines chains for, in display order.
var TaskKinds = []string{"broad", "narrow", "quick"}

// ErrRoleEntry is an entry of a role's chain that cannot run now: its model is not served.
var ErrRoleEntry = errors.New("role entry unavailable")

// RoleRuntime stands for the runtime of a role's version: its chain names the runtimes.
const RoleRuntime = "@role"

// RoleEntry is one runtime, provider and model of a role's chain.
type RoleEntry struct {
	Runtime  string `json:"runtime" yaml:"runtime"`
	Provider string `json:"provider" yaml:"provider"`
	Model    string `json:"model" yaml:"model"`
}

// ChainEntry is an entry of a role's chain as the routing file writes it: its runtime, provider and model, and the
// effort it runs with, "" for its role's default (issue #2155). What the entry is stays its RoleEntry, which a
// Dispatch records and a chain is walked by; the effort is read from the routing as it is when the entry runs.
type ChainEntry struct {
	RoleEntry `yaml:",inline"`

	Effort string `json:"effort,omitempty" yaml:"effort,omitempty"`
}

// RoleKindChain is one role's ordered chain for one Task kind, each entry with the effort it runs with: its own or
// its role's default, normalized to what its runtime and model take, "" when they take none.
type RoleKindChain struct {
	Kind    string
	Entries []ChainEntry
}

// RoleChains is one role's chains across every Task kind.
type RoleChains struct {
	Role   string
	Chains []RoleKindChain
}

type roleRouting map[string]map[string][]ChainEntry

// ValidTaskKind reports whether a Task's kind is one role routing knows.
func ValidTaskKind(kind string) bool { return slices.Contains(TaskKinds, kind) }

func routingSource(ctx context.Context, q *store.Queries) (string, error) {
	source, err := q.GetRoleRouting(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultRoleRouting, nil
	}
	return source, err
}

// RoleRouting returns the role routing's YAML.
func (s *Store) RoleRouting(ctx context.Context) (string, error) {
	return routingSource(ctx, s.read())
}

// RoleRoutingChains returns the effective role routing from the same routingSource that RoleRouting and RoleChainTx
// read (the stored row in role_routing when applied, otherwise the shipped DefaultRoleRouting), decoded with the same
// strict decoder and types as ApplyRoleRouting and ordered by Roles and TaskKinds. Each entry carries the effort a
// Task that names none runs it with (issue #2155).
func (s *Store) RoleRoutingChains(ctx context.Context) ([]RoleChains, error) {
	q := s.read()
	routing, err := decodeRouting(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]RoleChains, 0, len(Roles))
	for _, role := range Roles {
		chains := make([]RoleKindChain, 0, len(TaskKinds))
		for _, kind := range TaskKinds {
			entries := make([]ChainEntry, 0, len(routing[role][kind]))
			for _, entry := range routing[role][kind] {
				effort, err := EntryEffortTx(ctx, q, entry.RoleEntry, or(entry.Effort, RoleEffort(role, kind)))
				if err != nil {
					return nil, err
				}
				entries = append(entries, ChainEntry{RoleEntry: entry.RoleEntry, Effort: effort})
			}
			chains = append(chains, RoleKindChain{Kind: kind, Entries: entries})
		}
		out = append(out, RoleChains{Role: role, Chains: chains})
	}
	return out, nil
}

// ApplyRoleRouting stores the role routing's YAML once each entry of each chain is served.
func (s *Store) ApplyRoleRouting(ctx context.Context, source string) error {
	var routing roleRouting
	if err := decodeStrict(source, &routing); err != nil {
		return err
	}
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		if err := validateRouting(ctx, q, routing); err != nil {
			return err
		}
		return q.SetRoleRouting(ctx, source)
	})
}

func validateRouting(ctx context.Context, q *store.Queries, routing roleRouting) error {
	if _, ok := routing["planner"]; ok {
		return fmt.Errorf("%w: role planner was renamed to architect; use architect instead", storeerr.ErrInvalid)
	}
	if len(routing) != len(Roles) {
		return fmt.Errorf("%w: routing must contain %s", storeerr.ErrInvalid, strings.Join(Roles, ", "))
	}
	for _, role := range Roles {
		if len(routing[role]) != len(TaskKinds) {
			return fmt.Errorf("%w: %s must have broad, narrow and quick chains", storeerr.ErrInvalid, role)
		}
		for _, kind := range TaskKinds {
			chain := routing[role][kind]
			if len(chain) == 0 || len(chain) > MaxFallbacks+1 {
				return fmt.Errorf("%w: %s/%s must have 1 to %d entries", storeerr.ErrInvalid, role, kind, MaxFallbacks+1)
			}
			vendors := map[string]bool{}
			for index, entry := range chain {
				if entry.Provider == "" || entry.Model == "" || entry.Runtime == BotRuntime ||
					slices.ContainsFunc(chain[:index], func(e ChainEntry) bool { return e.RoleEntry == entry.RoleEntry }) {
					return fmt.Errorf("%w: %s/%s entry %d needs a unique worker runtime, provider and model",
						storeerr.ErrInvalid, role, kind, index+1)
				}
				// An entry's own effort is checked against what its runtime and model take; one without takes its
				// role's default, which is normalized when it runs (EntryEffortTx), so a routing written before
				// entries had efforts still applies.
				if err := CheckRoleEntryTx(ctx, q, entry.RoleEntry, entry.Effort); err != nil {
					return fmt.Errorf("%s/%s entry %d: %w", role, kind, index+1, err)
				}
				vendors[ModelVendor(entry.Runtime, entry.Model)] = true
			}
			if role == "reviewer" && (vendors[""] || len(vendors) < 2) {
				return fmt.Errorf("%w: reviewer/%s needs at least two identified vendors", storeerr.ErrInvalid, kind)
			}
		}
	}
	return nil
}

// ModelVendor is the vendor of a model, by its name, or by its runtime for none; "" when it cannot be told.
func ModelVendor(runtime, model string) string {
	model = model[strings.LastIndex(model, "/")+1:]
	switch {
	case strings.HasPrefix(model, "gpt-"), model == "" && runtime == "codex":
		return "openai"
	case strings.HasPrefix(model, "claude-"), slices.Contains([]string{"opus", "sonnet", "haiku"}, model),
		model == "" && runtime == "claude":
		return "anthropic"
	case strings.HasPrefix(model, "deepseek-"):
		return "deepseek"
	case strings.HasPrefix(model, "glm-"):
		return "zai"
	case isTencentHy(model):
		return "tencent"
	}

	// The other families the gateway serves (hypomnema models list, issue #997), by the prefix their makers give them.
	for prefix, vendor := range familyVendors {
		if strings.HasPrefix(strings.ToLower(model), prefix) {
			return vendor
		}
	}

	return ""
}

// familyVendors maps a model family's name prefix to its maker (issue #997). No two prefixes overlap.
var familyVendors = map[string]string{
	"gemini-":   "google",
	"qwen":      "alibaba",
	"kimi-":     "moonshot",
	"minimax-":  "minimax",
	"mimo-":     "xiaomi",
	"nemotron-": "nvidia",
	"grok-":     "xai",
	"longcat-":  "meituan",
}

// isTencentHy is whether a model name is one of Tencent's Hy models: hy3, hy4 or hy4-... (not hypernova-1).
func isTencentHy(model string) bool {
	rest, ok := strings.CutPrefix(model, "hy")
	if !ok || rest == "" || rest[0] < '0' || rest[0] > '9' {
		return false
	}
	digits := strings.TrimLeft(rest, "0123456789")
	return len(rest)-len(digits) == 1 && (digits == "" || digits[0] == '-')
}

// RoleChainTx is the chain the role routing names for a role and a Task's kind.
func RoleChainTx(ctx context.Context, q *store.Queries, role, kind string) ([]RoleEntry, error) {
	routing, err := decodeRouting(ctx, q)
	if err != nil {
		return nil, err
	}
	chain := make([]RoleEntry, 0, len(routing[role][kind]))
	for _, entry := range routing[role][kind] {
		chain = append(chain, entry.RoleEntry)
	}
	return chain, nil
}

// RoleEntryEffortTx is the effort the role routing gives an entry of a role's chain for a Task of the kind: the
// entry's own, else its role's default (RoleEffort), which an entry the routing has no more takes too. It is read
// from the routing as it is now, so a Task that keeps its entry runs it with the effort the owner last applied.
func RoleEntryEffortTx(ctx context.Context, q *store.Queries, role, kind string, entry RoleEntry) (string, error) {
	routing, err := decodeRouting(ctx, q)
	if err != nil {
		return "", err
	}
	for _, e := range routing[role][kind] {
		if e.RoleEntry == entry && e.Effort != "" {
			return e.Effort, nil
		}
	}
	return RoleEffort(role, kind), nil
}

func decodeRouting(ctx context.Context, q *store.Queries) (roleRouting, error) {
	source, err := routingSource(ctx, q)
	if err != nil {
		return nil, err
	}
	var routing roleRouting
	if err := decodeStrict(source, &routing); err != nil {
		return nil, err
	}
	return routing, nil
}

// CheckRoleEntryTx checks that an entry of a role's chain is served with the effort, and that its runtime and model
// take the effort (checkEntryEffort): ErrRoleEntry when they do not.
func CheckRoleEntryTx(ctx context.Context, q *store.Queries, entry RoleEntry, effort string) error {
	_, err := CheckModelTx(ctx, q, entry.Runtime, entry.Provider, entry.Model, effort)
	if err == nil {
		err = checkEntryEffort(ctx, q, entry, effort)
	}
	if err != nil {
		if errors.Is(err, storeerr.ErrInvalid) || errors.Is(err, storeerr.ErrNotFound) {
			return fmt.Errorf("%w: %s/%s: %w", ErrRoleEntry, entry.Provider, entry.Model, err)
		}
		return err
	}
	return nil
}
