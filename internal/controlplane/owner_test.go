package controlplane

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func migratedConfig(t *testing.T) Config {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)

	cfg, err := LoadConfig(func(name string) string {
		return map[string]string{"HYPOMNEMA_DATABASE_PATH": path}[name]
	})
	require.NoError(t, err)

	return cfg
}

func command(t *testing.T, cfg Config, args ...string) (string, error) {
	t.Helper()

	var out bytes.Buffer
	err := Command(t.Context(), cfg, args, strings.NewReader(""), &out)

	return out.String(), err
}

// Scenario: the owner sets up a node and an account on the server. The
// node's token is printed once; listing shows the node offline until it
// connects; its limit can be changed later.
func TestOwnerSetsUpANodeAndAnAccount(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)
	cfg.PublicURL = "https://hyp.example"

	out, err := command(t, cfg, "nodes", "add", "zm", "--max", "3")
	require.NoError(t, err)
	assert.Contains(t, out, "cap 3, reserved 0.0 CPU 0.0 GiB, allocatable 0.0 CPU 0.0 GiB")
	assert.Contains(t, out, "curl -fsSL https://hyp.example/install/node.sh | sh")
	assert.Regexp(t, `(?m)^hyp_node_v1_[A-Za-z0-9_-]+$`, out)

	out, err = command(t, cfg, "nodes", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\tzm\tactive\toffline\t0/3\t")

	// The owner changes the node's cap after adding it (issue #660), clears it and keeps some of the node back
	// (issue #731).
	out, err = command(t, cfg, "nodes", "set", "zm", "--max", "5")
	require.NoError(t, err)
	assert.Contains(t, out, "cap 5,")

	// A part that cannot be read changes nothing, not even the parts before it (PR #759).
	_, err = command(t, cfg, "nodes", "set", "zm", "--max", "none", "--reserve-memory", "invalid")
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	_, err = command(t, cfg, "nodes", "set", "zm", "--max", "none", "--reserve-cpu", "1", "--reserve-memory", "-1")
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	out, err = command(t, cfg, "nodes", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\tzm\tactive\toffline\t0/5\t", "the cap is still 5")

	out, err = command(t, cfg, "nodes", "set", "zm", "--reserve-memory", "1Gi")
	require.NoError(t, err)
	assert.Contains(t, out, "cap 5, reserved 0.0 CPU 1.0 GiB", "the cap and the CPU left out are kept")

	out, err = command(t, cfg, "nodes", "set", "zm", "--max", "none", "--reserve-cpu", "500m",
		"--reserve-memory", "2Gi")
	require.NoError(t, err)
	assert.Contains(t, out, "cap -, reserved 0.5 CPU 2.0 GiB")

	out, err = command(t, cfg, "nodes", "set", "zm", "--reserve-cpu", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "reserved 1.0 CPU 2.0 GiB", "the memory left out is kept")

	_, err = command(t, cfg, "nodes", "set", "zm")
	require.ErrorIs(t, err, ErrUsage, "a change names the cap or the reserve")

	_, err = command(t, cfg, "nodes", "set", "zm", "--max", "0")
	require.ErrorIs(t, err, ErrUsage, "no cap is said with none")

	out, err = command(t, cfg, "accounts", "add", "claude", "personal")
	require.NoError(t, err)
	assert.Contains(t, out, "(claude personal)")

	_, err = command(t, cfg, "teleport")
	require.ErrorIs(t, err, ErrUsage)
}

// Scenario: the owner makes a token for the laptop's coordinator, lists it,
// and revokes it. The secret is printed once and never listed.
func TestOwnerManagesClientTokens(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)

	out, err := command(t, cfg, "tokens", "add", "laptop", "--kind", "coordinator")
	require.NoError(t, err)
	assert.Contains(t, out, "token laptop (tok_")

	secret := regexp.MustCompile(`(?m)^hyp_coordinator_v1_\S+$`).FindString(out)
	require.NotEmpty(t, secret)

	id := regexp.MustCompile(`tok_\w+`).FindString(out)

	out, err = command(t, cfg, "tokens", "list")
	require.NoError(t, err)
	assert.Contains(t, out, id+"\tlaptop\tcoordinator\tactive")
	assert.NotContains(t, out, secret)

	_, err = command(t, cfg, "tokens", "add", "web", "--kind", "admin")
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	_, err = command(t, cfg, "tokens", "add", "web", "extra")
	require.ErrorIs(t, err, ErrUsage)

	out, err = command(t, cfg, "tokens", "revoke", id)
	require.NoError(t, err)
	assert.Contains(t, out, "revoked")

	out, err = command(t, cfg, "tokens", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\tcoordinator\trevoked ")
}

// Scenario: the owner rotates a node's token and later removes the node. The
// new token is printed once and never listed; a removed node is not listed
// and its name is free.
func TestOwnerRotatesANodeTokenAndRemovesTheNode(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)

	_, err := command(t, cfg, "nodes", "add", "zm")
	require.NoError(t, err)

	out, err := command(t, cfg, "nodes", "token", "add", "zm", "rotation")
	require.NoError(t, err)

	secret := regexp.MustCompile(`(?m)^hyp_node_v1_\S+$`).FindString(out)
	require.NotEmpty(t, secret)

	out, err = command(t, cfg, "nodes", "token", "list", "zm")
	require.NoError(t, err)
	assert.NotContains(t, out, secret)
	assert.Contains(t, out, "\tfirst\tactive\tnever used")

	first := regexp.MustCompile(`ntk_\w+`).FindString(out)

	_, err = command(t, cfg, "nodes", "token", "revoke", first)
	require.NoError(t, err)

	out, err = command(t, cfg, "nodes", "token", "list", "zm")
	require.NoError(t, err)
	assert.Contains(t, out, first+"\tfirst\trevoked ")
	assert.Contains(t, out, "\trotation\tactive")

	out, err = command(t, cfg, "nodes", "drain", "zm")
	require.NoError(t, err)
	assert.Contains(t, out, "drained")

	out, err = command(t, cfg, "nodes", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\tzm\tdrained\t")

	_, err = command(t, cfg, "nodes", "rm", "zm")
	require.NoError(t, err)

	out, err = command(t, cfg, "nodes", "list")
	require.NoError(t, err)
	assert.Empty(t, out)

	_, err = command(t, cfg, "nodes", "rm", "zm")
	require.ErrorIs(t, err, orchestration.ErrNotFound)

	_, err = command(t, cfg, "nodes", "add", "zm")
	require.NoError(t, err)
}

// Scenario: the owner makes the web's user on the server. The password comes
// on standard input and is never printed; a short one is refused; a new
// password is set the same way, and the list shows the user without it.
func TestOwnerMakesTheWebsUser(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)

	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := Command(t.Context(), cfg, args, strings.NewReader(stdin), &out)

		return out.String(), err
	}

	_, err := run("short\n", "users", "add", "admin")
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	out, err := run("correct horse\r\n", "users", "add", "admin")
	require.NoError(t, err)
	assert.Contains(t, out, "user admin")
	assert.NotContains(t, out, "correct horse")

	_, err = run("another one\n", "users", "add", "admin")
	require.ErrorIs(t, err, orchestration.ErrConflict)

	out, err = run("battery staple\n", "users", "passwd", "admin")
	require.NoError(t, err)
	assert.Contains(t, out, "every session of theirs has ended")

	_, err = run("battery staple\n", "users", "passwd", "nobody")
	require.ErrorIs(t, err, orchestration.ErrNotFound)

	out, err = run("", "users", "list")
	require.NoError(t, err)
	assert.Regexp(t, `usr_\S+\tadmin\tpassword set `, out)

	_, err = run("", "users", "add")
	require.ErrorIs(t, err, ErrUsage)
}
