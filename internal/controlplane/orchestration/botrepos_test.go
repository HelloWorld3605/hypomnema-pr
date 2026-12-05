package orchestration

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// repoWorld is the main Bot with its main chat, a project Bot that owns a repository (issue #1334), and the
// control plane's chat coordinator token.
type repoWorld struct {
	*world
	atlas  Bot
	main   Chat
	parent Token
}

func newRepoWorld(t *testing.T) repoWorld {
	t.Helper()

	w := newSeedWorld(t)
	ctx := t.Context()

	parent, _, err := w.s.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	main, _, err := w.s.OpenMainChat(ctx, "", "", "", ChatModel{})
	require.NoError(t, err)

	atlas, err := w.s.PutBot(ctx, Bot{Name: "Atlas", AgentSpec: AgentSpec{Instructions: "The Atlas project."}})
	require.NoError(t, err)

	atlas, err = w.s.SetBotRepos(ctx, atlas.ID, []string{"acme/atlas"})
	require.NoError(t, err)

	return repoWorld{world: w, atlas: atlas, main: main, parent: parent}
}

// fromBot is a Run created by a Bot's pi in its chat, as the client API makes it from the pi's token.
func (w repoWorld) fromBot(bot, chat, repo string, named bool) (Run, error) {
	return w.s.CreateRunOnce(w.t.Context(), Once{}, NewRun{
		Objective: "Fix the report", CreatedBy: "pi", Repo: repo, ChatID: chat, ChatNamed: named, Bot: bot,
		CoordinatorTokenID: w.parent.ID,
	})
}

// Scenario: issue #1334, decisions 1 and 2. The owner gives a project Bot its repository: the Bot lists it, and
// `repos list` shows the Bot. A second Bot's claim on it, in any spelling, is refused with the holder's name and
// changes nothing; the main Bot owns none. Removing the Bot frees the repository for another.
func TestARepositoryHasOneOwningBot(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	ctx := t.Context()

	assert.Equal(t, []string{"acme/atlas"}, w.atlas.Repos)

	_, err := w.s.AddRepo(ctx, "atlas", "acme/Atlas", "", "", "", "")
	require.NoError(t, err)

	repos, err := w.s.ListRepos(ctx)
	require.NoError(t, err)
	require.Len(t, repos, 1)
	assert.Equal(t, w.atlas.ID, repos[0].Bot, "the registered repository names the Bot that owns it")

	orbit, err := w.s.PutBot(ctx, Bot{Name: "Orbit"})
	require.NoError(t, err)

	for _, claim := range []string{"acme/atlas", "https://github.com/ACME/Atlas", "atlas"} {
		_, err = w.s.SetBotRepos(ctx, orbit.ID, []string{"acme/orbit", claim})
		require.ErrorIs(t, err, storeerr.ErrConflict, claim)
		assert.Contains(t, err.Error(), "Atlas", "the refusal names the Bot that holds it")
	}

	got, err := w.s.GetBot(ctx, orbit.ID)
	require.NoError(t, err)
	assert.Empty(t, got.Repos, "a refused claim changes nothing")

	_, err = w.s.SetBotRepos(ctx, DefaultBotID, []string{"acme/other"})
	require.ErrorIs(t, err, storeerr.ErrInvalid, "the main Bot owns no repository")

	_, err = w.s.ForceDeleteBot(ctx, w.atlas.ID)
	require.NoError(t, err)

	orbitNow, err := w.s.SetBotRepos(ctx, orbit.ID, []string{"acme/atlas"})
	require.NoError(t, err, "removing the Bot freed its repository")
	assert.Equal(t, []string{"acme/atlas"}, orbitNow.Repos)

	freed, err := w.s.SetBotRepos(ctx, orbit.ID, nil)
	require.NoError(t, err)
	assert.Empty(t, freed.Repos, "an empty list frees them all")
}

// Scenario: issue #1334, decisions 3 and 5, from the owner's CLI with no --chat. A Run on a repository a Bot owns is
// in that Bot's main chat, routed by repo_owner; with --chat the chat named wins; a repository no Bot owns goes to
// the main Bot's main chat, routed by default.
func TestAnOwnerRunGoesToTheBotThatOwnsItsRepository(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	ctx := t.Context()

	owned, err := w.s.CreateChatRunOnce(ctx, Once{}, NewRun{
		Objective: "Fix the report", CreatedBy: "laptop", Repo: "acme/Atlas",
	}, w.parent.Name)
	require.NoError(t, err)

	atlas, err := w.s.GetBot(ctx, w.atlas.ID)
	require.NoError(t, err)
	require.NotEmpty(t, atlas.MainChat, "the owning Bot's main chat is made when it has none")
	assert.Equal(t, atlas.MainChat, owned.ChatID)
	assert.Equal(t, w.atlas.ID, owned.Bot)
	assert.Equal(t, RoutedRepoOwner, owned.RoutedBy)
	assert.Equal(t, w.parent.ID, owned.CoordinatorTokenID)

	named, err := w.s.CreateChatRunOnce(ctx, Once{}, NewRun{
		Objective: "Fix it here", CreatedBy: "laptop", Repo: "acme/atlas", ChatID: w.main.ID, ChatNamed: true,
	}, w.parent.Name)
	require.NoError(t, err)
	assert.Equal(t, w.main.ID, named.ChatID, "the chat named wins")
	assert.Equal(t, RoutedChat, named.RoutedBy)

	unowned, err := w.s.CreateChatRunOnce(ctx, Once{}, NewRun{
		Objective: "Fix the tool", CreatedBy: "laptop", Repo: "acme/tooling",
	}, w.parent.Name)
	require.NoError(t, err)
	assert.Equal(t, w.main.ID, unowned.ChatID)
	assert.Equal(t, DefaultBotID, unowned.Bot)
	assert.Equal(t, RoutedDefault, unowned.RoutedBy)
}

// Scenario: issue #1334, decision 4. The main Bot creates a Run on a repository the project Bot owns: the Run goes to
// the project Bot's main chat, which is woken with it to plan it, and the main Bot's chat gets a line naming the Run
// and that chat. Naming its own chat keeps the Run there. A project Bot's Run on its own repository, or on one no Bot
// owns, stays in its chat.
func TestABotsRunOnARepositoryAnotherBotOwnsGoesToThatBot(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	ctx := t.Context()

	routed, err := w.fromBot(DefaultBotID, w.main.ID, "acme/atlas", false)
	require.NoError(t, err)

	atlas, err := w.s.GetBot(ctx, w.atlas.ID)
	require.NoError(t, err)
	assert.Equal(t, atlas.MainChat, routed.ChatID)
	assert.Equal(t, w.atlas.ID, routed.Bot)
	assert.Equal(t, RoutedRepoOwner, routed.RoutedBy)
	assert.Equal(t, w.parent.ID, routed.CoordinatorTokenID, "the owning Bot's pi, under the same coordinator, takes it")

	assert.Contains(t, w.lastLine(w.main.ID), "Run "+routed.ID+" went to chat "+atlas.MainChat+" of Atlas")

	notice := w.undelivered(atlas.MainChat)
	require.Len(t, notice, 1)
	assert.Contains(t, notice[0].Text, "created run "+routed.ID+" on acme/atlas from its chat "+w.main.ID)
	assert.Contains(t, notice[0].Text, "hypomnema runs show "+routed.ID)

	kept, err := w.fromBot(DefaultBotID, w.main.ID, "acme/atlas", true)
	require.NoError(t, err)
	assert.Equal(t, w.main.ID, kept.ChatID, "a chat named is kept")
	assert.Equal(t, RoutedChat, kept.RoutedBy)

	own, err := w.fromBot(w.atlas.ID, atlas.MainChat, "acme/atlas", false)
	require.NoError(t, err)
	assert.Equal(t, atlas.MainChat, own.ChatID)
	assert.Equal(t, RoutedOwnChat, own.RoutedBy)

	// Review round 1 of PR #1343: a project Bot that owns a repository does not keep a Run on one no Bot owns; it goes
	// to the main Bot, routed by default, as the issue's row 3 says ("whose Bot owns X or owns nothing").
	unowned, err := w.fromBot(w.atlas.ID, atlas.MainChat, "acme/tooling", false)
	require.NoError(t, err)
	assert.Equal(t, w.main.ID, unowned.ChatID)
	assert.Equal(t, DefaultBotID, unowned.Bot)
	assert.Equal(t, RoutedDefault, unowned.RoutedBy)
	assert.Contains(t, w.lastLine(atlas.MainChat), "Run "+unowned.ID+" went to chat "+w.main.ID)

	// A Bot that owns nothing keeps its Run on a repository no Bot owns.
	orbit, err := w.s.PutBot(ctx, Bot{Name: "Orbit"})
	require.NoError(t, err)
	side, err := w.s.CreateChat(ctx, orbit.ID, "Orbit's chat")
	require.NoError(t, err)

	kept2, err := w.fromBot(orbit.ID, side.ID, "acme/tooling", false)
	require.NoError(t, err)
	assert.Equal(t, side.ID, kept2.ChatID)
	assert.Equal(t, RoutedOwnChat, kept2.RoutedBy)
}

// Scenario: review rounds 1 and 2 of PR #1343. A create retried after the upgrade, with the same request and key as
// one made before it, returns the first Run: the receipt kept before ChatNamed existed still matches the request, with
// no chat named and with one (`runs create --chat`, whose request named the chat only by ChatID then).
func TestARunCreateRetriedAcrossTheUpgradeReturnsTheFirstRun(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	ctx := t.Context()

	for _, c := range []struct {
		key string
		nr  NewRun
	}{
		{"retry", NewRun{Objective: "Fix the tool", CreatedBy: "laptop", Repo: "acme/tooling"}},
		{"review-explicit", NewRun{
			Objective: "Review the tool", CreatedBy: "laptop", Repo: "acme/tooling", ChatID: w.main.ID, ChatNamed: true,
		}},
	} {
		first, err := w.s.CreateChatRunOnce(ctx, Once{}, c.nr, w.parent.Name)
		require.NoError(t, err, c.key)

		// NewRun as main had it before this change, and the receipt its create kept.
		before := struct {
			Objective          string
			CreatedBy          string
			Repo               string
			Base               string
			CoordinatorTokenID string
			ChatID             string
			Uses               []string
			Bot                string
		}{Objective: c.nr.Objective, CreatedBy: c.nr.CreatedBy, Repo: c.nr.Repo, ChatID: c.nr.ChatID}
		hash, err := requestHash("runs.create", before)
		require.NoError(t, err)
		response, err := json.Marshal(first.ID)
		require.NoError(t, err)
		require.NoError(t, store.New(w.db).InsertReceipt(ctx, store.InsertReceiptParams{
			Caller: "tok_laptop", RequestID: c.key, Method: "runs.create", PayloadHash: hash,
			Response: string(response), Now: 1,
		}))

		again, err := w.s.CreateChatRunOnce(ctx, Once{Caller: "tok_laptop", Key: c.key}, c.nr, w.parent.Name)
		require.NoError(t, err, c.key)
		assert.Equal(t, first.ID, again.ID, c.key)
	}
}

// Scenario: issue #1358. A Bot's create on a repository another Bot owns, retried with the same key but now naming
// its own chat (`runs create --chat`), asks for another route than the Run the key made, which went to the owning
// Bot: it is refused as a key used for another request, and so is the reverse, a create that named the chat retried
// without it. A retry with the same intent returns the first Run.
func TestARunCreateRetriedWithAnotherRouteOnTheSameKeyIsRefused(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	ctx := t.Context()

	create := func(key string, named bool) (Run, error) {
		return w.s.CreateRunOnce(ctx, Once{Caller: "tok_pi", Key: key}, NewRun{
			Objective: "Fix the report", CreatedBy: "pi", Repo: "acme/atlas", ChatID: w.main.ID, ChatNamed: named,
			Bot: DefaultBotID, CoordinatorTokenID: w.parent.ID,
		})
	}

	for _, c := range []struct {
		key         string
		first, then bool
		route       RoutedBy
	}{
		{"routed-then-named", false, true, RoutedRepoOwner},
		{"named-then-routed", true, false, RoutedChat},
	} {
		first, err := create(c.key, c.first)
		require.NoError(t, err, c.key)
		assert.Equal(t, c.route, first.RoutedBy, c.key)

		again, err := create(c.key, c.first)
		require.NoError(t, err, c.key)
		assert.Equal(t, first.ID, again.ID, c.key)

		_, err = create(c.key, c.then)
		require.ErrorIs(t, err, ErrIdempotencyConflict, c.key)
	}
}

// Scenario: issue #1687. A keyed create that named the main chat (`runs create --chat`) returns the moved Run when
// retried after the owner changes the main chat (`moveMainRunsTx`, #1169), both for a Bot's create and for an
// owner's create. Retrying the same key without `--chat` is still refused, and a Run created without `--chat` that
// moved with the main chat still refuses a retry that adds `--chat`.
func TestARunCreateWithNamedChatRetriesAfterTheMainChatMoves(t *testing.T) {
	t.Parallel()

	w := newRepoWorld(t)
	ctx := t.Context()

	botCreate := func(key, repo string, named bool) (Run, error) {
		return w.s.CreateRunOnce(ctx, Once{Caller: "tok_pi", Key: key}, NewRun{
			Objective: "Fix the report", CreatedBy: "pi", Repo: repo, ChatID: w.main.ID, ChatNamed: named,
			Bot: DefaultBotID, CoordinatorTokenID: w.parent.ID,
		})
	}

	ownerReq := NewRun{
		Objective: "Fix it here", CreatedBy: "laptop", Repo: "acme/atlas", ChatID: w.main.ID, ChatNamed: true,
	}

	botFirst, err := botCreate("bot-named-moved", "acme/atlas", true)
	require.NoError(t, err)
	assert.Equal(t, w.main.ID, botFirst.ChatID)
	assert.Equal(t, RoutedChat, botFirst.RoutedBy)

	ownerFirst, err := w.s.CreateChatRunOnce(ctx, Once{Caller: "tok_laptop", Key: "owner-named-moved"},
		ownerReq, w.parent.Name)
	require.NoError(t, err)
	assert.Equal(t, w.main.ID, ownerFirst.ChatID)
	assert.Equal(t, RoutedChat, ownerFirst.RoutedBy)

	ownFirst, err := botCreate("bot-own-moved", "acme/tooling", false)
	require.NoError(t, err)
	assert.Equal(t, w.main.ID, ownFirst.ChatID)
	assert.Equal(t, RoutedOwnChat, ownFirst.RoutedBy)

	fresh, err := w.s.CreateChatWithID(ctx, "", DefaultBotID, "new main chat", ChatModel{})
	require.NoError(t, err)
	_, err = w.s.SetMainChat(ctx, DefaultBotID, fresh.ID)
	require.NoError(t, err)
	require.NotEqual(t, w.main.ID, fresh.ID)

	botAgain, err := botCreate("bot-named-moved", "acme/atlas", true)
	require.NoError(t, err)
	assert.Equal(t, botFirst.ID, botAgain.ID)
	assert.Equal(t, fresh.ID, botAgain.ChatID)
	assert.Equal(t, RoutedChat, botAgain.RoutedBy)

	_, err = botCreate("bot-named-moved", "acme/atlas", false)
	require.ErrorIs(t, err, ErrIdempotencyConflict, "dropping --chat on the same key is still refused after a move")

	ownerAgain, err := w.s.CreateChatRunOnce(ctx, Once{Caller: "tok_laptop", Key: "owner-named-moved"},
		ownerReq, w.parent.Name)
	require.NoError(t, err)
	assert.Equal(t, ownerFirst.ID, ownerAgain.ID)
	assert.Equal(t, fresh.ID, ownerAgain.ChatID)
	assert.Equal(t, RoutedChat, ownerAgain.RoutedBy)

	_, err = botCreate("bot-own-moved", "acme/tooling", true)
	require.ErrorIs(t, err, ErrIdempotencyConflict, "adding --chat on a Run not created by RoutedChat is refused")

	// A pre-RoutedBy Run (empty routed_by) falls back to comparing chat IDs: matching chat is accepted, mismatched
	// chat is refused.
	legacy, err := botCreate("legacy-empty-routed-by", "acme/atlas", true)
	require.NoError(t, err)
	_, err = w.db.ExecContext(ctx, `UPDATE runs SET routed_by = NULL WHERE id = ?`, legacy.ID)
	require.NoError(t, err)

	legacyAgain, err := botCreate("legacy-empty-routed-by", "acme/atlas", true)
	require.NoError(t, err)
	assert.Equal(t, legacy.ID, legacyAgain.ID)

	_, err = w.db.ExecContext(ctx, `UPDATE runs SET chat_id = ? WHERE id = ?`, fresh.ID, legacy.ID)
	require.NoError(t, err)
	_, err = botCreate("legacy-empty-routed-by", "acme/atlas", true)
	require.ErrorIs(t, err, ErrIdempotencyConflict, "empty routed_by with mismatched chat is still refused")
}

// Scenario: issue #1334, decision 6. The main Bot, given a to-do no project Bot fits, keeps it and says why: the item
// carries its reason, shown as not passed. A project Bot cannot say it, nor the main Bot on an item it does not have;
// passing the item on clears the reason.
func TestTheMainBotSaysWhyItPassedAToDoToNoBot(t *testing.T) {
	t.Parallel()

	w := newPassWorld(t)
	ctx := t.Context()
	reason := "It needs the client's billing account, and no project Bot has it."

	kept, err := w.s.Inbox().Edit(ctx, inboxstore.Change{Actor: asBot(DefaultBotID), ID: w.item.ID,
		Revision: w.item.Revision}, inboxstore.Edit{NotPassed: &reason})
	require.NoError(t, err)
	assert.Equal(t, reason, kept.NotPassed)
	assert.Equal(t, inboxstore.Assignee{Kind: inboxstore.ABot, Name: DefaultBotID}, kept.Assignee, "the item stays")

	_, err = w.s.Inbox().Edit(ctx, inboxstore.Change{Actor: asBot(w.beyond.ID), ID: kept.ID, Revision: kept.Revision},
		inboxstore.Edit{NotPassed: &reason})
	require.ErrorIs(t, err, storeerr.ErrForbidden, "only the main Bot says it")

	to := inboxstore.Assignee{Kind: inboxstore.ABot, Name: w.beyond.ID}
	_, err = w.s.Inbox().Edit(ctx, inboxstore.Change{Actor: asBot(DefaultBotID), ID: kept.ID, Revision: kept.Revision},
		inboxstore.Edit{NotPassed: &reason, Assignee: &to})
	require.ErrorIs(t, err, storeerr.ErrInvalid, "not with a pass")

	passed, err := w.pass(DefaultBotID, kept, to)
	require.NoError(t, err)
	assert.Empty(t, passed.NotPassed, "passing it on clears the reason")

	_, err = w.s.Inbox().Edit(ctx, inboxstore.Change{Actor: asBot(DefaultBotID), ID: passed.ID,
		Revision: passed.Revision}, inboxstore.Edit{NotPassed: &reason})
	require.Error(t, err, "the main Bot says it only of an item it has")
}

// Scenario: issue #1334, decision 7. A pass to a Bot that was removed is refused, and the main Bot's wake-up lists
// only the Bots there are, each with the repositories it owns.
func TestAPassToARemovedBotIsRefused(t *testing.T) {
	t.Parallel()

	w := newPassWorld(t)
	ctx := t.Context()

	_, err := w.s.SetBotRepos(ctx, w.beyond.ID, []string{"acme/atlas"})
	require.NoError(t, err)

	require.NoError(t, w.s.DeleteBot(ctx, w.vmap.ID))

	_, err = w.pass(DefaultBotID, w.item, inboxstore.Assignee{Kind: inboxstore.ABot, Name: w.vmap.ID})
	require.ErrorIs(t, err, storeerr.ErrNotFound)

	other, err := w.s.Inbox().Create(ctx, inboxOwner, inboxstore.NewTodo{
		Title: "Another", State: inboxstore.Open, Source: inboxstore.Source{Kind: inboxstore.ByHand},
		Assignee: inboxstore.Assignee{Kind: inboxstore.Me},
	})
	require.NoError(t, err)

	other, err = w.s.Inbox().HandWith(ctx, inboxstore.Change{Actor: inboxOwner, ID: other.ID, Revision: other.Revision},
		DefaultBotID, inboxstore.HandInput{Prompt: "Do it"})
	require.NoError(t, err)

	wakes := w.wakes(other.Chat)
	require.Len(t, wakes, 1)
	assert.NotContains(t, wakes[0], w.vmap.ID, "a removed Bot is not offered")
	assert.Contains(t, wakes[0], "Repositories: acme/atlas.")
	assert.Contains(t, wakes[0], "not_passed")
}
