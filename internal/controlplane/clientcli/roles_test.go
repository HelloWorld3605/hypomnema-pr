package clientcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #1336): the role routing is a role's, not a profile's. `hypomnema roles routing` prints it, and
// `hypomnema profiles routing`, its spelling until 2026-11-28, still does for one release; the list of commands names
// the new spelling only.
func TestRolesRoutingAndItsOldSpellingFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "roles", "routing")
	require.NoError(t, err)
	assert.Contains(t, out, "implementer:")
	assert.Contains(t, out, "architect:")
	assert.Contains(t, out, "reviewer:")

	old, err := w.cmd(t, "profiles", "routing")
	require.NoError(t, err)
	assert.Equal(t, out, old, "the old spelling prints the same")

	// On a fresh DB before any routing-apply, --chains agrees with `roles routing` on the effective default chains.
	defaultChains, err := w.cmd(t, "roles", "routing", "--chains")
	require.NoError(t, err)
	assert.Contains(t, defaultChains, "implementer/broad\t#1\tclaude\tclaude-subscription/claude-opus-5-5\t")
	assert.Contains(t, defaultChains, "architect/broad\t#1\tclaude\tclaude-subscription/claude-opus-5-5\t")
	assert.Contains(t, defaultChains, "implementer/quick\t#2\tomp\topencode-go/DeepSeek V4.1 Flash 1017\t")
	assert.Contains(t, defaultChains, "reviewer/quick\t#1\tcodex\tcodex-subscription/gpt-6.2-sol\t")

	// Reverse: once a custom mapping is stored via routing-apply, --chains prints the saved chains, not the default.
	storedYAML := `implementer:
  broad: &chain
    - {runtime: codex, provider: codex-subscription, model: gpt-6.1-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
  narrow: *chain
  quick: *chain
architect: {broad: *chain, narrow: *chain, quick: *chain}
explorer: {broad: *chain, narrow: *chain, quick: *chain}
reviewer: {broad: *chain, narrow: *chain, quick: *chain}
`
	_, err = w.cmdIn(t, storedYAML, "roles", "routing-apply", "-")
	require.NoError(t, err)

	chains, err := w.cmd(t, "roles", "routing", "--chains")
	require.NoError(t, err)
	assert.Contains(t, chains, "implementer/broad\t#1\tcodex\tcodex-subscription/gpt-6.1-sol\t")
	assert.NotContains(t, chains, "claude-opus-5-5")
	assert.Contains(t, chains, "reviewer/quick\t#1\tcodex\tcodex-subscription/gpt-6.1-sol\t")

	_, err = w.cmd(t, "roles", "metrics")
	require.NoError(t, err)

	_, err = w.cmd(t, "profiles", "metrics")
	require.NoError(t, err)

	assert.Contains(t, Usage(), "hypomnema roles routing\n")
	assert.NotContains(t, Usage(), "hypomnema profiles routing")
	assert.Contains(t, Commands(), "roles")
}

// Scenario (issue #1336): the owner lists a Bot's saved settings and restores the first, which brings back its
// instructions; the memory stays. --instructions-file sets them, and --persona-file, its name until 2026-11-28, too.
func TestABotsVersionsFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	_, err := w.cmdIn(t, "You answer about maps.\n", "bots", "set", "maps", "--instructions-file", "-")
	require.NoError(t, err)

	var changed openapi.Bot
	w.jsonCmd(t, &changed, "You answer about roads.\n", "bots", "set", "maps", "--persona-file", "-")
	assert.Equal(t, "You answer about roads.", changed.Instructions)

	out, err := w.cmd(t, "bots", "versions", "maps")
	require.NoError(t, err)
	assert.Contains(t, out, "v2\t")
	assert.Contains(t, out, "save by owner")

	var versions openapi.BotVersionList
	w.jsonCmd(t, &versions, "", "bots", "versions", "maps")
	require.Len(t, versions.Data, 2)

	var restored openapi.Bot
	w.jsonCmd(t, &restored, "", "bots", "restore", "maps", versions.Data[1].Id)
	assert.Equal(t, "You answer about maps.", restored.Instructions)

	out, err = w.cmd(t, "bots", "versions", "maps")
	require.NoError(t, err)
	assert.Contains(t, out, "restore by owner from "+versions.Data[1].Id)
}

// Scenario (issue #2065): a caller passing --profile planner to tasks create gets a clear error naming architect.
func TestTasksCreatePlannerErrorsNamingArchitect(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	var run openapi.Run
	w.jsonCmd(t, &run, "", "runs", "create", "Design module")

	_, err := w.cmd(t, "tasks", "create", run.Id, "--profile", "planner", "--spec", "Design the module")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architect")

	_, err = w.cmdIn(t, "name: planner\ndescription: Old pinned planner.\nruntime: claude\n",
		"profiles", "apply", "-")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architect")
}
