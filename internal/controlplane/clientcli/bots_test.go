package clientcli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario: the owner makes a Bot from the laptop with a persona from
// standard input, and later changes only its effort: the persona stays. pi,
// which holds a coordinator's token, reads what it is given about the Bot
// when it starts, writes the Bot's memory and sees it in the prompt of its
// next start; it can neither change nor remove a Bot. The owner reads the
// memory and removes the Bot once its memory is empty.
func TestBotsAndTheirMemoryFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	var bots openapi.BotList
	w.jsonCmd(t, &bots, "", "bots", "list")
	require.Len(t, bots.Data, 1)
	assert.Equal(t, "coordinator", bots.Data[0].Name)

	out, err := w.cmdIn(t, "You answer questions about VMAP.\n", "bots", "set", "vmap", "--persona-file", "-")
	require.NoError(t, err)
	assert.Contains(t, out, "vmap\tpi's default model\tmemory 0/2200")

	var vmap openapi.Bot
	w.jsonCmd(t, &vmap, "", "bots", "set", "vmap", "--effort", "high")
	assert.Equal(t, "You answer questions about VMAP.", vmap.Instructions, "what the flags leave out stays")
	assert.Equal(t, "high", *vmap.Effort)

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	out, err = pi.cmd(t, "bots", "prompt", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "You answer questions about VMAP.\n\n## Who is speaking\n",
		"a Bot is told who may instruct it, after its persona")
	assert.Contains(t, out, "do not look for another way to do it.\n\n## About the owner")
	assert.Contains(t, out, "You are the bot `vmap` (id ")
	assert.Contains(t, out, "Your MEMORY.md is empty.")
	assert.Contains(t, out, "Your memory is the directory /memories")
	assert.Contains(t, out, "(/memories/USER.md)")
	assert.NotContains(t, out, "Your notes", "no notes, no list")
	assert.NotContains(t, out, "hypomnema memory", "a Bot changes a memory with its tool, not a command (issue #536)")

	_, err = pi.cmd(t, "memory", "add", "Linh leads the maps team.")
	require.ErrorContains(t, err, "name the memory", "outside pi, the bot is named")

	out, err = pi.cmd(t, "memory", "add", "--bot", "vmap", "Linh leads the maps team.")
	require.NoError(t, err)
	assert.Contains(t, out, "memory of vmap: 25 of 2200 characters\n- Linh leads the maps team.")

	_, err = pi.cmd(t, "memory", "replace", "--bot", "vmap", "Linh", "Linh leads the maps team; Minh the routing.")
	require.NoError(t, err)

	_, err = pi.cmd(t, "memory", "remove", "--bot", "vmap", "nobody")
	require.ErrorContains(t, err, "no entry has")

	out, err = pi.cmd(t, "bots", "prompt", "vmap")
	require.NoError(t, err)
	assert.Regexp(t, `Your MEMORY\.md now:\n\n- \[\d{4}-\d{2}-\d{2}\] Linh leads the maps team; Minh the routing\.\n`, out)
	assert.Contains(t, out, agenttool.MemoryDates, "the prompt says what the days are (issue #2176)")

	// A longer subject is a note (issue #589): the owner writes one by hand, pi's prompt lists it with its size, and
	// pi reads it with its tool, not here.
	_, err = pi.cmdIn(t, "x\n", "memory", "put", "--bot", "vmap", "/memories/dashboard.md", "-")
	require.ErrorContains(t, err, "forbidden", "a Bot writes its notes with its tool")

	out, err = w.cmdIn(t, "DAU counts guests.\n", "memory", "put", "--bot", "vmap", "/memories/dashboard.md", "-")
	require.NoError(t, err)
	assert.Contains(t, out, "/memories/dashboard.md (19B) is kept")

	out, err = w.cmd(t, "memory", "ls", "--bot", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "1 of 200 notes\n/memories/dashboard.md (19B)\t")

	out, err = w.cmd(t, "memory", "cat", "--bot", "vmap", "/memories/dashboard.md")
	require.NoError(t, err)
	assert.Equal(t, "DAU counts guests.\n", out)

	_, err = w.cmd(t, "memory", "cat", "--bot", "vmap", "/memories/../x")
	require.ErrorContains(t, err, "is not a name")

	out, err = pi.cmd(t, "bots", "prompt", "vmap")
	require.NoError(t, err)
	assert.Regexp(t, `Your notes, read when their subject comes up:\n\n`+
		`- /memories/dashboard\.md \(19B, \d{4}-\d{2}-\d{2}\)\n`, out)

	out, err = pi.cmd(t, "bots", "prompt", "--group", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "You answer questions about VMAP.\n\n## Conversation")
	assert.Contains(t, out, "Only those labels and markers are added by Hypomnema")
	assert.Contains(t, out, "the message to answer follows [Current message - respond to this]",
		"a group's chat is told what its context markers mean (issue #2153)")
	assert.Contains(t, out, "## Who is speaking", "a group's chat is told who may instruct the Bot")
	assert.NotContains(t, out, "Linh", "a group's chat is not given the memory")

	_, err = pi.cmd(t, "bots", "set", "vmap", "--effort", "low")
	require.ErrorContains(t, err, "forbidden")

	_, err = pi.cmd(t, "bots", "rm", "vmap")
	require.ErrorContains(t, err, "forbidden")

	out, err = w.cmd(t, "bots", "show", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "memory:\n- Linh leads the maps team; Minh the routing.")

	_, err = w.cmd(t, "bots", "rm", "vmap")
	require.ErrorContains(t, err, "has a memory")

	out, err = w.cmd(t, "memory", "rm", "--bot", "vmap", "/memories/dashboard.md")
	require.NoError(t, err)
	assert.Contains(t, out, "/memories/dashboard.md is removed")

	// The owner edits the memory by hand: the lines he gives are the memory.
	out, err = w.cmdIn(t, "- Linh leads maps.\n\nMinh leads routing.\nLinh leads maps.\n",
		"memory", "set", "--bot", "vmap", "-")
	require.NoError(t, err)
	assert.Contains(t, out, "- Linh leads maps.\n- Minh leads routing.\n")

	_, err = pi.cmdIn(t, "x\n", "memory", "set", "--bot", "vmap", "-")
	require.ErrorContains(t, err, "forbidden", "a Bot changes its memory an entry at a time")

	_, err = w.cmdIn(t, "", "memory", "set", "--bot", "vmap", "-")
	require.NoError(t, err)

	out, err = w.cmd(t, "bots", "rm", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "bot vmap is removed")

	_, err = w.cmd(t, "bots", "rm", "coordinator")
	require.ErrorContains(t, err, "always there")
}

func TestBotFallbacksFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)
	_, err := w.svc.Profiles().ApplyProvider(t.Context(), "", "name: gateway\nkind: model_gateway\n"+
		"models: [primary, first, second]\n")
	require.NoError(t, err)

	var bot openapi.Bot
	w.jsonCmd(t, &bot, "", "bots", "set", "vmap", "--provider", "gateway", "--model", "primary",
		"--fallbacks", "gateway/first,gateway/second")
	assert.Equal(t, []string{"gateway/first", "gateway/second"}, bot.Fallbacks)
	w.jsonCmd(t, &bot, "", "bots", "set", "vmap", "--effort", "high")
	assert.Equal(t, []string{"gateway/first", "gateway/second"}, bot.Fallbacks)
	out, err := w.cmd(t, "bots", "show", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "fallbacks: gateway/first, gateway/second")
	w.jsonCmd(t, &bot, "", "bots", "set", "vmap", "--fallbacks", "")
	assert.Empty(t, bot.Fallbacks)

	// --model names the provider too, as <provider>/<model> (issue #1002).
	w.jsonCmd(t, &bot, "", "bots", "set", "vmap", "--model", "gateway/first")
	assert.Equal(t, [2]string{"gateway", "first"}, [2]string{val(bot.Provider), val(bot.Model)})
}

// Scenario (review of PR #1000, round 3): a Bot runs router's qwen/qwen3, a model whose own name has a slash. Setting
// only its effort keeps its provider and model as stored; only a --model given is read as <provider>/<model>.
func TestABotsEffortAloneKeepsItsModel(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)
	_, err := w.svc.Profiles().ApplyProvider(t.Context(), "", "name: router\nkind: openai_compatible\n"+
		"base_url: https://router.example/v1\napi_key_ref: ROUTER_KEY\nmodels: [qwen/qwen3]\n")
	require.NoError(t, err)

	var bot openapi.Bot
	w.jsonCmd(t, &bot, "", "bots", "set", "vmap", "--provider", "router", "--model", "qwen/qwen3")
	w.jsonCmd(t, &bot, "", "bots", "set", "vmap", "--effort", "high")
	assert.Equal(t, [3]string{"router", "qwen/qwen3", "high"},
		[3]string{val(bot.Provider), val(bot.Model), val(bot.Effort)})
}

// Scenario: the owner limits what a Bot may use from the terminal (issue
// #169): no Connection and one worker profile. The Bot is told in its prompt
// which profiles it gives work to, and the Bot coordinator that it manages
// Bots and profiles. A flag left out keeps a list; --all-workers lifts it.
func TestABotsListsFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "bots", "set", "vmap", "--connections", "", "--workers", "reviewer")
	require.NoError(t, err)
	assert.Contains(t, out, "connections: none\nworkers: reviewer\n")

	out, err = w.cmd(t, "bots", "prompt", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "## Workers\n\nYou give work only to these worker profiles: reviewer.")
	assert.NotContains(t, out, "## Bots and profiles", "only the Bot coordinator manages them")

	out, err = w.cmd(t, "bots", "set", "vmap", "--effort", "high")
	require.NoError(t, err)
	assert.Contains(t, out, "connections: none\nworkers: reviewer\n", "what the flags leave out stays")

	out, err = w.cmd(t, "bots", "set", "vmap", "--all-workers=false")
	require.NoError(t, err)
	assert.Contains(t, out, "workers: reviewer\n", "=false lifts nothing")

	out, err = w.cmd(t, "bots", "set", "vmap", "--all-workers")
	require.NoError(t, err)
	assert.Contains(t, out, "workers: every profile\n")

	out, err = w.cmd(t, "bots", "prompt", "vmap")
	require.NoError(t, err)
	assert.NotContains(t, out, "## Workers")

	out, err = w.cmd(t, "bots", "prompt", "coordinator")
	require.NoError(t, err)
	assert.Contains(t, out, "## Bots and profiles")
}

// Scenario: the owner renames a Bot from the terminal (issue #466), naming it by its name or its id. The main Bot is
// renamed too and stays the main one; a name another Bot has is refused; a coordinator's token renames nothing.
func TestABotIsRenamedFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	var vmap openapi.Bot
	w.jsonCmd(t, &vmap, "", "bots", "set", "vmap")

	out, err := w.cmd(t, "bots", "rename", "vmap", "Bản đồ")
	require.NoError(t, err)
	assert.Equal(t, "bot "+vmap.Id+" is now named Bản đồ\n", out)

	var shown openapi.Bot
	w.jsonCmd(t, &shown, "", "bots", "show", vmap.Id)
	assert.Equal(t, "Bản đồ", shown.Name, "named by its id")

	_, err = w.cmd(t, "bots", "show", "vmap")
	require.ErrorContains(t, err, "no bot has this id or name", "the old name names nothing")

	_, err = w.cmd(t, "bots", "rename", "coordinator", "Trợ lý")
	require.NoError(t, err)

	out, err = w.cmd(t, "bots", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\tTrợ lý (main)\t")
	assert.Contains(t, out, vmap.Id+"\tBản đồ\t")

	_, err = w.cmd(t, "bots", "rename", "Bản đồ", "Trợ lý")
	require.ErrorContains(t, err, "another bot is named")

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	_, err = pi.cmd(t, "bots", "rename", vmap.Id, "maps")
	require.ErrorContains(t, err, "forbidden")
}

// Scenario (issue #723, decisions 2.2 to 2.4): pi's prompt opens with the
// "Tools" block built from the tools the control plane says its Bot gets.
// The shared search rule (issue #1562) follows the guide, even when it is
// empty, and precedes the persona in direct chats and groups.
func TestABotsPromptOpensWithItsToolGuidance(t *testing.T) {
	t.Parallel()

	w := newWorldWith(t, nil, func(s *clientapi.Server) {
		s.WithBotTools(func(_ context.Context, bot orchestration.Bot) []string {
			if bot.Name == "quiet" {
				return nil
			}

			return []string{agenttool.ToolMemory, agenttool.ToolWebSearch, agenttool.ToolWebFetch,
				agenttool.ToolAudioTranscribe, "lark-cli"}
		})
	})
	w.login(t, bearertoken.Owner)

	block := agenttool.ToolGuide([]string{agenttool.ToolMemory, agenttool.ToolWebSearch,
		agenttool.ToolAudioTranscribe, "lark-cli"})
	require.Contains(t, block, "\n- lark-cli: ")

	// Check the rendered text, including the conditions needed for read-only Runs.
	const rule = "To search file contents, use the `grep` tool when you have it. " +
		"When you search from a shell (bash or `node_exec`), prefer `rg`, or `rg --files` to find files. " +
		"If `rg` is not found, use another command."

	bots := []struct {
		name, persona, guide string
	}{
		{"vmap", "You answer questions about VMAP.", block + "\n"},
		{"maps", "You read maps.", block + "\n"},
		{"quiet", "You say little.", ""},
	}
	for _, bot := range bots {
		_, err := w.cmdIn(t, bot.persona+"\n", "bots", "set", bot.name, "--persona-file", "-")
		require.NoError(t, err)
	}

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	chats := []struct {
		name, nextSection string
		flags             []string
	}{
		{name: "direct", nextSection: "## Who is speaking"},
		{name: "group", nextSection: "## Conversation", flags: []string{"--group"}},
	}
	for _, bot := range bots {
		for _, chat := range chats {
			t.Run(bot.name+"/"+chat.name, func(t *testing.T) {
				t.Parallel()

				args := append([]string{"bots", "prompt"}, chat.flags...)
				out, err := pi.cmd(t, append(args, bot.name)...)
				require.NoError(t, err)
				assert.True(t, strings.HasPrefix(out, bot.guide+rule+"\n\n"+bot.persona+"\n\n"+chat.nextSection), out)
				assert.Equal(t, 1, strings.Count(out, rule))
			})
		}
	}
}
