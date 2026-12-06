package controlplane

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// newRepoWorld is a control plane whose GitHub App is installed on o/a and o/b, beside the fake's own repositories,
// and whose github.com:default Connection is used in chats.
func newRepoWorld(t *testing.T) *appWorld {
	t.Helper()

	w := newAppWorld(t)
	w.gh.Repositories = append(w.gh.Repositories, "o/a", "o/b")

	resp, body := w.register()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode, body)
	w.install()

	_, err := w.svc.SetConnection(t.Context(), serviceproxy.GitHubID, "default", "", "conn-github-com-default", nil)
	require.NoError(t, err)

	return w
}

// botChat makes a Bot with scopes and a chat of it, and returns the Bot's id and the chat's.
func (w *appWorld) botChat(scopes map[string]orchestration.ConnectionScope) (string, string) {
	w.t.Helper()

	b, err := w.svc.PutBot(w.t.Context(), orchestration.Bot{Name: "support", Scopes: scopes})
	require.NoError(w.t, err)

	chat, err := w.svc.CreateChat(w.t.Context(), b.ID, "client group")
	require.NoError(w.t, err)

	return b.ID, chat.ID
}

// limitedTo is a Bot's scope of github.com:default limited to repos.
func limitedTo(repos ...string) map[string]orchestration.ConnectionScope {
	return map[string]orchestration.ConnectionScope{"github.com:default": {Repositories: repos}}
}

// lastAuth is the Authorization GitHub was last sent at path.
func (w *appWorld) lastAuth(path string) string {
	w.t.Helper()

	auth := ""
	for _, r := range w.gh.Requests() {
		if r.Path == path {
			auth = r.Auth
		}
	}

	return auth
}

// Scenario (issue #2237): the owner limits the support Bot's GitHub to o/a. Its gh reads GitHub with a token of the
// App limited to o/a, asked for with o/a's id and nothing else, and never with the Connection's token: o/a answers,
// o/b, which the App is installed on too, is hidden by GitHub, and a request that names no repository goes with the
// same limited token.
func TestABotLimitedToItsRepositoriesReadsGitHubWithATokenOfThem(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	bot, chat := w.botChat(limitedTo("O/a"))
	gh := w.ghOf(chat, bot)
	before := len(w.gh.TokenBodies())

	status, body := gh.get("repos/o/a")
	require.Equal(t, http.StatusOK, status, body)

	bodies := w.gh.TokenBodies()[before:]
	require.Len(t, bodies, 1, "one token is made")
	assert.JSONEq(t, fmt.Sprintf(`{"repository_ids":[%d]}`, w.gh.RepositoryID("o/a")), bodies[0],
		"the token is asked for o/a alone, with the App's own permissions")
	assert.Equal(t, "Bearer "+githubapptest.Token(len(w.gh.Scopes())), w.lastAuth("/repos/o/a"),
		"o/a is read with that token, not the Connection's")

	status, _ = gh.get("repos/o/b")
	assert.Equal(t, http.StatusNotFound, status, "GitHub hides o/b from a token of o/a")
	assert.NotEqual(t, "Bearer "+connToken, w.lastAuth("/repos/o/b"))

	status, _ = gh.get("user")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "Bearer "+githubapptest.Token(len(w.gh.Scopes())), w.lastAuth("/user"),
		"a request that names no repository goes with the limited token too")
	assert.Len(t, w.gh.TokenBodies()[before:], 1, "the token is kept while it lives")

	for _, r := range w.gh.Requests() {
		assert.NotEqual(t, "Bearer "+connToken, r.Auth, "the Connection's token never reaches GitHub: %s", r.Path)
	}
}

// Scenario (issue #2237): a Bot the owner did not limit reads GitHub as before: a request about a repository the App
// is not installed on goes with the Connection's token.
func TestABotNotLimitedReadsGitHubWithItsConnection(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	bot, chat := w.botChat(nil)
	gh := w.ghOf(chat, bot)
	before := len(w.gh.TokenBodies())

	status, _ := gh.get("repos/o/elsewhere")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "Bearer "+connToken, w.lastAuth("/repos/o/elsewhere"))

	status, _ = gh.get("user")
	require.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "Bearer "+connToken, w.lastAuth("/user"))
	assert.Empty(t, w.gh.TokenBodies()[before:], "no token of the App is made")
}

// Scenario (issue #2237): the owner limits a Bot to a repository the App is not installed on. Its gh is refused with
// why, naming the repository, and nothing reaches GitHub with the Connection's token or any other.
func TestABotLimitedToARepositoryTheAppDoesNotCoverIsRefused(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	bot, chat := w.botChat(limitedTo("o/a", "o/uncovered"))
	gh := w.ghOf(chat, bot)
	sent := len(w.gh.Requests())

	status, body := gh.get("repos/o/a")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "the GitHub App is not installed on o/uncovered")
	assert.Len(t, w.gh.Requests(), sent, "nothing is sent to GitHub")
}

// Scenario (issue #2237): a Bot's limited token lives less than TokenMargin, so the next request makes a new one,
// limited as the first was.
func TestABotsLimitedTokenIsMadeAgainWhenItEnds(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	w.gh.TokenLife = 10 * time.Minute
	bot, chat := w.botChat(limitedTo("o/a"))
	gh := w.ghOf(chat, bot)
	before := len(w.gh.TokenBodies())

	status, _ := gh.get("repos/o/a")
	require.Equal(t, http.StatusOK, status)
	first := w.lastAuth("/repos/o/a")

	status, _ = gh.get("repos/o/a")
	require.Equal(t, http.StatusOK, status)

	bodies := w.gh.TokenBodies()[before:]
	require.Len(t, bodies, 2, "a token close to its end is made again")
	assert.Equal(t, bodies[0], bodies[1])
	assert.NotEqual(t, first, w.lastAuth("/repos/o/a"), "the second request goes with the new token")
}

// Scenario (issue #2237): only the owner changes the repositories a Bot's gh reaches; the main Bot, from its chat,
// cannot take a Bot's limit away.
func TestOnlyTheOwnerChangesABotsGitHubRepositories(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	bot, _ := w.botChat(limitedTo("o/a"))

	main, err := w.svc.CreateChat(t.Context(), orchestration.DefaultBotID, "setup")
	require.NoError(t, err)

	b, err := w.svc.GetBot(t.Context(), bot)
	require.NoError(t, err)
	assert.Equal(t, []string{"o/a"}, b.Scopes["github.com:default"].Repositories)

	b.Scopes = nil
	_, err = w.svc.PutBotFromChat(t.Context(), main.ID, b)
	require.ErrorIs(t, err, orchestration.ErrForbidden)

	b.Scopes = limitedTo("o/a")
	b.Instructions = "Answer the clients."
	_, err = w.svc.PutBotFromChat(t.Context(), main.ID, b)
	require.NoError(t, err, "its other settings stay the main Bot's to change")
}

// limit sets, as the owner does, the repositories bot's github.com:default is limited to.
func (w *appWorld) limit(bot string, repos ...string) {
	w.t.Helper()

	b, err := w.svc.GetBot(w.t.Context(), bot)
	require.NoError(w.t, err)

	b.Scopes = limitedTo(repos...)
	_, err = w.svc.PutBot(w.t.Context(), b)
	require.NoError(w.t, err)
}

// Scenario (review of #2244): gh keeps its tunnel open between requests. The owner limits the Bot while it is open,
// then narrows the limit: each next request on the same tunnel goes with a token of the repositories it is limited to
// now, never the Connection's or the wider one's.
func TestABotsGitHubLimitAppliesOnAnOpenTunnel(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	bot, chat := w.botChat(nil)
	gh := w.ghOf(chat, bot)

	status, _ := gh.get("repos/o/elsewhere")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "Bearer "+connToken, w.lastAuth("/repos/o/elsewhere"))

	w.limit(bot, "o/a", "o/b")

	status, _ = gh.get("repos/o/elsewhere")
	assert.Equal(t, http.StatusNotFound, status, "the limit applies at the next request on the open tunnel")
	assert.NotEqual(t, "Bearer "+connToken, w.lastAuth("/repos/o/elsewhere"))

	status, _ = gh.get("repos/o/b")
	require.Equal(t, http.StatusOK, status)
	wide := w.lastAuth("/repos/o/b")

	w.limit(bot, "o/a")

	status, _ = gh.get("repos/o/b")
	assert.Equal(t, http.StatusNotFound, status, "a narrowed limit applies at the next request too")
	assert.NotEqual(t, wide, w.lastAuth("/repos/o/b"))
}

// Scenario (review of #2244, issue #802): gh --paginate follows GitHub's Link to /repositories/{id}/…, which the proxy
// learns the name of with GET /repositories/{id}. For a limited Bot that read goes with the limited token, and for a
// Bot whose limit makes no token nothing is sent to GitHub.
func TestABotLimitedToItsRepositoriesLooksUpARepositoryIDWithItsToken(t *testing.T) {
	t.Parallel()

	t.Run("limited", func(t *testing.T) {
		t.Parallel()

		w := newRepoWorld(t)
		bot, chat := w.botChat(limitedTo("o/a"))
		gh := w.ghOf(chat, bot)

		gh.get(fmt.Sprintf("repositories/%d/issues", w.gh.RepositoryID("o/b")))

		lookup := fmt.Sprintf("/repositories/%d", w.gh.RepositoryID("o/b"))
		require.NotEmpty(t, w.lastAuth(lookup), "the id is looked up")

		for _, r := range w.gh.Requests() {
			assert.NotEqual(t, "Bearer "+connToken, r.Auth, "the Connection's token never reaches GitHub: %s", r.Path)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()

		w := newRepoWorld(t)
		bot, chat := w.botChat(limitedTo("o/a", "o/uncovered"))
		gh := w.ghOf(chat, bot)
		sent := len(w.gh.Requests())

		status, body := gh.get(fmt.Sprintf("repositories/%d/issues", w.gh.RepositoryID("o/a")))
		assert.Equal(t, http.StatusForbidden, status)
		assert.Contains(t, body, "the GitHub App is not installed on o/uncovered")
		assert.Len(t, w.gh.Requests(), sent, "nothing is sent to GitHub")
	})
}
