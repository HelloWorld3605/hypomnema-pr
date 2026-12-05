package profilestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// Each entry of a role's chain carries its own effort (issue #2155), as every rung of an oh-my-opencode chain names
// its own reasoning level (docs/guide/agent-model-matching.md:102-157, 72bd9757): `effort:` on the entry of the
// routing file. An entry without one takes its role's default (RoleEffort). The effort is checked against what the
// entry's runtime and model take when the routing is applied (CheckRoleEntryTx) and normalized to the nearest level
// they take when a Task runs on it (EntryEffortTx), as oh-my-opencode normalizes "reasoning and variant ... to what
// the model supports" (agent-model-matching.md:279).

// RoleEffort is the effort an entry of a role's chain for a Task of the kind runs with when the entry names none and
// the Task none either (issue #2155; owner, 2026-12-05): from oh-my-opencode's agent-model-matching.md, architect
// xhigh (:149), the plan reviewer xhigh (:105), the deep and unspecified workers medium (:152, :157), explore low
// (:102) and quick low (:155), which every role's quick chain takes.
func RoleEffort(role, kind string) string {
	switch {
	case kind == "quick":
		return "low"
	case role == "architect" || role == "reviewer":
		return "xhigh"
	case role == "explorer":
		return "low"
	default:
		return "medium"
	}
}

// runtimeEfforts are the efforts a worker of the runtime can be given, nil for one that takes none. Claude Code takes
// the five (node/claude runner, --effort); Codex has none above xhigh (node/codex runner, effort); omp and pi take
// pi's levels, which reach max (clientcli piThinkingLevels); opencode is given no effort (node/acp prepareOpencode),
// and agy has no effort flag (node/acp prepareAgy): an Antigravity model states its level in its name.
func runtimeEfforts(runtime string) []string {
	switch runtime {
	case "codex":
		return Efforts[:len(Efforts)-1]
	case "opencode", "agy":
		return nil
	default:
		return Efforts
	}
}

// AntigravityVariant is the effort an Antigravity model's name states, "" when it states none: Antigravity sells a
// model as variants, gemini-4-neon-low|medium|high|xhigh (modelgateway/prices antigravityEfforts). The level is part
// of the model's id, and the native agy runtime has no effort flag, so the entry's effort is the variant's (issue
// #2155; no reference does this: an inference from the id).
func AntigravityVariant(kind, model string) string {
	if kind != ProviderAntigravitySubscription {
		return ""
	}
	for _, level := range []string{"low", "medium", "high", "xhigh"} {
		if strings.HasSuffix(model, "-"+level) {
			return level
		}
	}
	return ""
}

// entryEfforts are the efforts an entry's runtime passes and its model takes, in Efforts' order, and the level its
// name states when it is an Antigravity variant. A model models.dev gives no efforts is taken to take every effort its
// runtime passes. That is our own choice, not the reference's: oh-my-opencode's resolveField
// (packages/model-core/src/model-settings-compatibility.ts:83, 72bd9757) tries the model family's levels and gives
// no level (undefined) for a model whose family it does not know.
func entryEfforts(runtime, kind, model string) (levels []string, variant string) {
	if variant = AntigravityVariant(kind, model); variant != "" {
		return []string{variant}, variant
	}
	levels = runtimeEfforts(runtime)
	if known, ok := prices.Efforts(kind, model); ok {
		levels = slices.DeleteFunc(slices.Clone(levels), func(e string) bool { return !slices.Contains(known, e) })
	}
	return levels, ""
}

// ClampEffort is the effort nearest to the one asked for that levels holds, at or below it, "" when levels holds none
// there: oh-my-opencode's clampReasoningLevel (packages/model-core/src/reasoning-level.ts:28-37, 72bd9757), which
// walks down the ladder from the level asked for.
func ClampEffort(effort string, levels []string) string {
	at := slices.Index(Efforts, effort)
	for i := at; i >= 0; i-- {
		if slices.Contains(levels, Efforts[i]) {
			return Efforts[i]
		}
	}
	return ""
}

// EntryEffortTx is the effort a Task runs an entry with when it asks for effort: the level an Antigravity variant
// states, else the nearest level its runtime and model take (ClampEffort). An entry whose provider cannot be read
// keeps the effort; CheckRoleEntryTx refuses it.
func EntryEffortTx(ctx context.Context, q *store.Queries, entry RoleEntry, effort string) (string, error) {
	row, err := q.GetProvider(ctx, entry.Provider)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return effort, nil
	case err != nil:
		return "", fmt.Errorf("reading provider %s: %w", entry.Provider, err)
	}
	levels, variant := entryEfforts(entry.Runtime, row.Kind, entry.Model)
	if variant != "" {
		return variant, nil
	}
	return ClampEffort(effort, levels), nil
}

// checkEntryEffort refuses an effort the entry's runtime and model do not take, and one that disagrees with the level
// an Antigravity variant's name states.
func checkEntryEffort(ctx context.Context, q *store.Queries, entry RoleEntry, effort string) error {
	if effort == "" {
		return nil
	}
	row, err := q.GetProvider(ctx, entry.Provider)
	if err != nil {
		return fmt.Errorf("reading provider %s: %w", entry.Provider, err)
	}
	levels, variant := entryEfforts(entry.Runtime, row.Kind, entry.Model)
	switch {
	case variant != "" && effort != variant:
		return fmt.Errorf("%w: model %s states its own effort %s; effort %s disagrees with it", storeerr.ErrInvalid,
			entry.Model, variant, effort)
	case len(levels) == 0:
		return fmt.Errorf("%w: runtime %s takes no effort for model %s; leave effort out", storeerr.ErrInvalid,
			entry.Runtime, entry.Model)
	case !slices.Contains(levels, effort):
		return fmt.Errorf("%w: model %s on runtime %s does not take effort %s; it takes %s", storeerr.ErrInvalid,
			entry.Model, entry.Runtime, effort, strings.Join(levels, ", "))
	}
	return nil
}
