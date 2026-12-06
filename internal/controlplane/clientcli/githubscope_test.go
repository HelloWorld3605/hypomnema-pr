package clientcli

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #2237): the owner limits a Bot's gh to some repositories of the github.com Connection. The Bot
// shows them, and its prompt names them, in a chat and in a group; the limit is taken away with label=all.
func TestTheOwnerLimitsABotsGitHubToSomeRepositories(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	_, err := w.svc.SetConnection(t.Context(), "github.com", "default", "", "conn-secret", nil)
	require.NoError(t, err)

	var limited openapi.Bot

	w.jsonCmd(t, &limited, "", "bots", "set", "support", "--github-repos", "default=o/a, O/B")
	assert.Equal(t, map[string]openapi.ConnectionScope{
		"github.com:default": {Dashboards: []int64{}, Repositories: &[]string{"o/a", "o/b"}},
	}, limited.Scopes, "kept in lower case")

	shown, err := w.cmd(t, "bots", "show", "support")
	require.NoError(t, err)
	assert.Contains(t, shown, "github.com:default repositories: o/a, o/b\n")

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	for _, args := range [][]string{{"bots", "prompt", "support"}, {"bots", "prompt", "--group", "support"}} {
		out, err := pi.cmd(t, args...)
		require.NoError(t, err)
		assert.Contains(t, out, "## GitHub\n\nYour `gh` reaches only these GitHub repositories: o/a, o/b. A request "+
			"about any other repository fails", args)
	}

	_, err = w.cmd(t, "bots", "set", "support", "--github-repos", "default=o/a/x")
	require.ErrorContains(t, err, `"o/a/x" is not a repository's owner/name`)

	var all openapi.Bot

	w.jsonCmd(t, &all, "", "bots", "set", "support", "--github-repos", "default=all")
	assert.Empty(t, all.Scopes)

	out, err := pi.cmd(t, "bots", "prompt", "support")
	require.NoError(t, err)
	assert.NotContains(t, out, "## GitHub", "a Bot that is not limited is told nothing of it")
}
