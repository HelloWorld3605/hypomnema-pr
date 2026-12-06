// Package agentapi is what an agent's tool launcher asks the control plane
// (issue #103, step 3): which accounts of an Integration the agent may use,
// and a short-lived token for one of them. It is one API for every agent.
// Who the agent is decides what it gets:
//
//   - a worker presents its Dispatch's own key and gets the Connections its
//     Run was given; when a coordinator created the Run, only while the owner
//     still allows them for chats;
//   - the coordinator presents its coordinator token and gets the Connections
//     the owner switched on for chats; a Bot, with its pi's or its Routine's
//     token, only those on its list, if it has one (issue #169);
//   - the owner's own token gets every Connection, as it can already read the
//     vault.
//
// A user Connection, the owner's own sign-in through an app (issue #468),
// acts as him, so it is narrower still: only the owner's token, and the pi of
// a Bot that may use it on the owner's own turn in its chat, may use it
// (issue #618), as a personal OpenMausBot installation gives every bot the
// person's connected apps (docs/composio.md). A worker, a coordinator token
// and a Routine's script never get it, whatever the switches say, as
// OpenMausBot keeps a person's connected app to the requests that are that
// person's own and out of a team (server/cloud-team.ts).
//
// An agent's tools server lists and calls here the control plane's tools
// (tools.go, issue #536), each given to the agent kinds its definition names:
// the memory's (memory.go), show_artifact (artifacts.go), the gateway's, the
// web's (issue #354, web.go) and generate_image (issue #492, images.go),
// Superset's for an agent given a Superset Connection (superset.go), a Bot's
// pi's own Routines (routines.go), and
// the browser every agent shares (issues #212, #536), a worker's and a Bot's
// pi's; and the tools of the phone a node holds (issue #417, device.go).
//
// A refresh token and a client secret never pass through here: the token it
// returns is the access token, good for about an hour. It is handed only for
// an Integration that does not go through the service proxy; Google and Lark
// do (issues #154, #175), so an agent gets none for them, and the proxy asks
// this package who the agent is and what it may use.
package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/superset"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Store is what the API needs of orchestration.
type Store interface {
	AuthenticateToken(ctx context.Context, secret string) (orchestration.Token, error)
	AgentSessionOf(ctx context.Context, secret string) (orchestration.AgentSession, error)
	ConnectionsOf(ctx context.Context, integration string) ([]orchestration.Connection, error)
	// ListGitHosts and KindOfHost say which git hosts are of a kind: a tool for a kind of host (glab) acts on a
	// Connection of any of them (issue #740).
	ListGitHosts(ctx context.Context) ([]orchestration.GitHost, error)
	serviceproxy.HostKinds
	GetBot(ctx context.Context, name string) (orchestration.Bot, error)
	// OwnerTurn says whether a chat's pi works on the owner's own request now (issue #468).
	OwnerTurn(ctx context.Context, chatID string) (bool, error)
	ReadRun(ctx context.Context, chatID string) (bool, error)
	// RoutineRunOf is the live run of a Routine's script's token, or of the Routine's run a pi's chat was opened for;
	// empty when there is none (a read's sign-in item names it, issue #1023).
	RoutineRunOf(ctx context.Context, tok orchestration.Token) (string, error)
	// RoutineScriptReads says whether a Routine's run's script reads only, by the run's own snapshot (issue #1023).
	RoutineScriptReads(ctx context.Context, runID string) (bool, error)
	// ChatTurn names the turn a chat's pi works on now, empty between turns (issue #817).
	ChatTurn(ctx context.Context, chatID string) (string, error)
	// ApprovedOnce says whether the owner approved a chat's request once and it has not run (issue #748).
	ApprovedOnce(ctx context.Context, n orchestration.NewApproval) (bool, error)
	// ShowArtifact and ArtifactMakerOfDispatch show an artifact for the show_artifact tool (issue #536), a
	// worker's as its Run's chat's.
	ShowArtifact(ctx context.Context, by orchestration.ArtifactMaker, in orchestration.ShowArtifact,
	) (orchestration.Artifact, bool, error)
	ArtifactMakerOfDispatch(ctx context.Context, dispatchID string) (orchestration.ArtifactMaker, error)
	// ActionPolicies are the owner's answers for a Connection's actions: the "Tools" block leaves out a remote
	// server's tool he set to never (review of PR #2024).
	ActionPolicies(ctx context.Context, integration, label string) (map[string]string, error)
	// KeepMCPApp keeps the app of a remote MCP server's tool a Bot's pi called, in its chat (issue #1772).
	KeepMCPApp(ctx context.Context, in orchestration.NewMCPApp) (orchestration.MCPApp, error)
	// ToolSwitchesOfDispatch are a worker's tool switches, its profile version's (issue #536, step 7).
	ToolSwitchesOfDispatch(ctx context.Context, dispatchID string) (agenttool.ToolSwitches, error)
	Memories() *memorystore.Store
	// Channels says whether a chat is a Lark group's, which gets no memory tool (issue #589).
	Channels() *channelstore.Store
	// Routines keeps the Routines, for a Bot's pi's routines tool (issue #536).
	Routines() *routinestore.Store
	// Grantable*, IsMainChat and Request* serve request_connection, request_skill and request_repo (#471, #2230).
	GrantableConnections(ctx context.Context, bot orchestration.Bot) ([]orchestration.Connection, error)
	GrantableSkills(ctx context.Context, bot orchestration.Bot) ([]orchestration.Skill, error)
	GrantableRepos(ctx context.Context, bot orchestration.Bot) ([]orchestration.Repo, error)
	IsMainChat(ctx context.Context, botID, chatID string) (bool, error)
	RequestConnection(ctx context.Context, botID, chatID, use, reason string) (orchestration.ConnectionRequest, error)
	RequestSkill(ctx context.Context, botID, chatID, skill, reason string) (orchestration.ConnectionRequest, error)
	RequestRepo(ctx context.Context, botID, chatID, repo, reason string) (orchestration.ConnectionRequest, error)
	// Inbox keeps the owner's to-dos, for a Bot's pi's inbox tools (issue #1004); InboxWorkOf is where a pi works
	// on them, its chat or the Routine's run the chat was opened for, and InboxAttempt its attempt at the item it
	// names, which an Approval it asks records.
	Inbox() *inboxstore.Store
	InboxWorkOf(ctx context.Context, chatID string) (inboxstore.Work, error)
	InboxAttempt(ctx context.Context, todoID, bot, chatID string) (string, error)
	// SearchChats and ChatAround serve chat_search (issue #805): the Bot's own earlier chats, by words and around a
	// message.
	SearchChats(ctx context.Context, chatID, query string, limit int) ([]orchestration.ChatHit, error)
	ChatAround(ctx context.Context, chatID, chat string, around int64, window int) (orchestration.ChatWindow, error)
	// SSHOfDispatch says whether a Dispatch's repository is cloned over SSH, and its host's keys, for the SSH key
	// (issue #625).
	SSHOfDispatch(ctx context.Context, dispatchID string) (hostKeys string, overSSH bool, err error)
}

// Token is a Connection's access token and when it ends.
type Token struct {
	AccessToken string
	ExpiresAt   time.Time
	// ClientID is the id of the Connection's app when its tool needs it
	// beside the token: a Lark app's id. Not a secret.
	ClientID string
}

// Tokens gives a Connection's access token, fresh. It is the control plane's
// own wiring over the vault: this package never opens a secret.
type Tokens func(ctx context.Context, integration, label string) (Token, error)

// Browser is the browser every agent shares (issue #193): its tools, and one
// call of a tool in the tab of the agent named.
type Browser interface {
	Tools(ctx context.Context) ([]browser.Tool, error)
	Call(ctx context.Context, agent, tool string, arguments json.RawMessage) (json.RawMessage, error)
}

// Server serves the agent API.
type Server struct {
	store   Store
	tokens  Tokens
	browser Browser
	// web and images are the gateway's tools a worker is given by its runtime, which runtimeOf reads,
	// and a Bot's pi (issues #354, #492); nil when the control plane gave none.
	web       Web
	images    Images
	audio     Audio
	runtimeOf RuntimeOf
	// muse is the Muse pool's tools (muse.go), given as the web's are.
	muse Muse
	// listening runs listen_search (listening.go); nil: no agent gets it.
	listening Listening
	// device is the phone a node holds (issue #417); nil when the control plane gave none.
	device Device
	// browserTakes films the agents' tabs (issue #1189, browsertakes.go); nil when the control plane gave none.
	browserTakes BrowserTakes
	// exec runs agents' commands on the nodes' machines (issue #543, nodes.go); nil when the control plane gave none.
	exec *nodeExec
	// nodeUse starts the phone's node's stopped machine for a node tool (issue #1083); nil starts none.
	nodeUse NodeUse
	videos  *videoTools
	// relay sends Superset's tools' requests through the service proxy (issue #536); nil when the control
	// plane gave none.
	relay Relay
	// messaging reads the owner's WhatsApp and Zalo for their tools (#638, #680); nil when the control plane gave none.
	messaging Messaging
	// judge decides a send tool as the service proxy decides a request (#645, #680); nil sends nothing.
	judge Judge
	// routines starts a Routine's run for a Bot's pi's routines tool (issue #536); nil when the control plane
	// gave none.
	routines Routines
	// gitSSHKey is the control plane's SSH key for git (issue #625, gitssh.go); nil when the control plane gave
	// none.
	gitSSHKey GitSSHKey
	// githubApp is the owner's GitHub App's tokens and CI waits for workers (issue #1262); nil when none is wired.
	githubApp GitHubApp
	// meetings is what the meetings' tools read (issue #1023, meetings.go); nil when the control plane gave none.
	meetings Meetings
	// bg runs a Bot's background commands (issue #1084, background.go); nil when the control plane gave none.
	bg Background
	// botFiles reads a Bot's folder, so that a file its Inbox comment names counts as its work only when it is
	// there (issue #1206, botfiles.go); nil reads none.
	botFiles BotFiles
	// secrets is the vault's secrets for every Bot and worker (issue #1785, secrets.go); nil gives none.
	secrets Secrets
	// mask hides the values agents read from the vault in the tools' answers (issue #1785); nil hides none.
	mask *secretmask.Masker
	// remote is the remote MCP servers' tools (issue #1772, mcp.go); nil gives none.
	remote RemoteMCP
	logger *slog.Logger
	// calls is how many tool calls run now (ToolCalls).
	calls atomic.Int64
	// appReads tracks asynchronous MCP App page reads (issue #1994).
	appReads sync.WaitGroup
}

// WaitMCPApps waits for any in-flight asynchronous MCP App page reads to finish.
func (s *Server) WaitMCPApps() { s.appReads.Wait() }

// ToolCalls is how many agents' tool calls run now, for `hypomnema update` to wait for before it stops the control
// plane, as it waits for Bots' turns (issue #1060).
func (s *Server) ToolCalls() int { return int(s.calls.Load()) }

// counted counts the calls of a tool route while they run.
func (s *Server) counted(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.calls.Add(1)
		defer s.calls.Add(-1)

		h(w, r)
	}
}

// New returns a Server.
func New(store Store, tokens Tokens, logger *slog.Logger) *Server {
	return &Server{store: store, tokens: tokens, logger: logger}
}

// WithBrowser gives agents the shared browser. Without it the browser's
// routes answer that there is none.
func (s *Server) WithBrowser(b Browser) *Server {
	s.browser = b

	return s
}

// Register adds the API's routes to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+agenttool.PathConnections, s.connections)
	mux.HandleFunc("POST "+agenttool.PathToken, s.token)
	mux.HandleFunc("GET "+agenttool.PathDeviceTools, s.deviceTools)
	mux.HandleFunc("POST "+agenttool.PathDeviceCall, s.counted(s.deviceCall))
	mux.HandleFunc("GET "+agenttool.PathTools, s.listTools)
	mux.HandleFunc("POST "+agenttool.PathToolsCall, s.counted(s.callTool))
	mux.HandleFunc("GET "+agenttool.PathGitSSHKey, s.gitSSHKeyFor)
	mux.HandleFunc("POST "+agenttool.PathGitHubToken, s.githubToken)
	mux.HandleFunc("POST "+agenttool.PathGitHubPRCreateToken, s.githubToken)
	mux.HandleFunc("GET "+agenttool.PathCIWait, s.ciWait)
	mux.HandleFunc("POST "+agenttool.PathBackground, s.background)
	mux.HandleFunc("POST "+agenttool.PathSecretMask, s.secretMask)
}

// agent is who asks: what it is called in the log, and which Connections of
// an Integration it may use.
type agent struct {
	name string
	may  func(c orchestration.Connection) bool
	// offered is what the agent's tools are listed for, whoever's turn it is: a Bot's pi keeps the owner's own
	// accounts' tools between his turns, and may decides each call (issue #748). nil is may.
	offered func(c orchestration.Connection) bool
	// dispatchID is set for a worker; coordinator and owner say which token
	// it was otherwise.
	dispatchID  string
	coordinator bool
	owner       bool
	// chatID is the chat a pi's own token is bound to, and bot that pi's Bot's id.
	chatID  string
	bot     string
	readRun bool
	// readLive says the read run the agent works in still goes: a read run's rights to the owner's accounts end with
	// the run (issue #1071), while its chat reads only for good (readRun).
	readLive bool
	// routine is the read Routine whose check script asks, with its run's token; empty for any other agent.
	routine string
	// ownerReadOnly says the agent's Bot only reads the owner's own accounts (orchestration.Bot.OwnerAccounts,
	// issue #1023): its pi in every chat and its Routines' scripts.
	ownerReadOnly bool
	// scope is the dashboards a Bot's agent may read of a Superset
	// Connection (issue #562); nil for every other agent, which reads all.
	scope func(label string) superset.Scope
	// githubRepos are the repositories a Bot's agent reaches of each github.com Connection it is limited on (issue
	// #2237); nil for every other agent.
	githubRepos map[string][]string
	// key names the agent's own tab in the shared browser: a worker's is its
	// Dispatch's, so a new Dispatch starts on a new tab.
	key string
	// botSwitches are a Bot's pi's tool switches, its Bot's as read for this request (tools.go).
	botSwitches agenttool.ToolSwitches
	// botRow is a Bot's pi's Bot as read for this request, for the Connections it may ask for
	// (connectionrequests.go).
	botRow orchestration.Bot
}

// who is whose the agent's gateway calls are.
func (a agent) who() Who { return Who{DispatchID: a.dispatchID, ChatID: a.chatID} }

func (a agent) isBotPi() bool { return a.chatID != "" && a.bot != "" }

func (a agent) hasAgentTools() bool { return a.owner || a.dispatchID != "" || a.isBotPi() }

func (a agent) proxyCaller() serviceproxy.Caller {
	return serviceproxy.Caller{
		Name: a.name, DispatchID: a.dispatchID, Coordinator: a.coordinator, ChatID: a.chatID, ReadRun: a.readRun,
		Bot: a.bot, OwnerReadOnly: a.ownerReadOnly, GitHubRepos: a.githubRepos,
	}
}

// githubReposOf are a Bot's repositories of each github.com Connection its scope limits (issue #2237).
func githubReposOf(bot orchestration.Bot) map[string][]string {
	var out map[string][]string

	for use := range bot.Scopes {
		if repos, limited := bot.GitHubRepos(use); limited {
			if out == nil {
				out = map[string][]string{}
			}

			out[use] = repos
		}
	}

	return out
}

var errNoCredential = errors.New("the agent's credential is missing or no longer works")

// authenticate reads the bearer token and says who it is.
func (s *Server) authenticate(r *http.Request) (agent, error) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || secret == "" {
		return agent{}, errNoCredential
	}

	kind, err := bearertoken.Parse(secret)
	if err != nil {
		return agent{}, errNoCredential
	}

	if kind != bearertoken.Session && kind != bearertoken.Owner && kind != bearertoken.Coordinator &&
		kind != bearertoken.Bot {
		return agent{}, errNoCredential
	}

	if kind == bearertoken.Session {
		session, err := s.store.AgentSessionOf(r.Context(), secret)
		if err != nil {
			return agent{}, errNoCredential
		}

		return agent{
			name: "dispatch " + session.DispatchID, dispatchID: session.DispatchID, key: "d-" + session.DispatchID,
			// A Run a coordinator created was given only what the coordinator may use, and keeps it only while
			// the coordinator may: the owner's switch and its Bot's scopes are read now, not when the Run was
			// made (AgentSession.May). The owner's own sign-in is never a worker's.
			may:           session.May,
			ownerReadOnly: session.OwnerReadOnly,
		}, nil
	}

	token, err := s.store.AuthenticateToken(r.Context(), secret)
	if err != nil {
		return agent{}, errNoCredential
	}

	// Each kind that may ask is named; a kind added later gets nothing until it is added here.
	switch token.Kind {
	case bearertoken.Owner:
		return agent{
			name: "owner token " + token.ID, owner: true, key: "o-" + token.ID,
			may: func(orchestration.Connection) bool { return true },
		}, nil
	case bearertoken.Coordinator:
		return agent{
			name: "coordinator token " + token.ID, coordinator: true, key: "c-" + token.ID,
			may: func(c orchestration.Connection) bool { return c.Chats && !c.User() },
		}, nil
	case bearertoken.Bot:
		// A Bot uses what the coordinator does, narrowed to its list, read now as the owner's switch is (issue
		// #169, after OpenMausBot's connector scopes, enforced where the call is relayed).
		bot, err := s.store.GetBot(r.Context(), token.Bot)
		if err != nil {
			return agent{}, errNoCredential
		}

		// A Routine's script's token (issue #211) is bound to its Bot and no chat: its tab is its Routine's.
		// A Routine's run is never the owner's turn: one that should act as him needs a grant of its own.
		if token.Routine != "" {
			// By the access its run started with: a change of the Routine meanwhile changes nothing of it (review
			// of #1037).
			reads, err := s.store.RoutineScriptReads(r.Context(), token.RoutineRun)
			if err != nil {
				return agent{}, errNoCredential
			}

			if reads {
				// The check of a read Routine reads with the same rights as its runs, with the same token a script
				// of any Routine has (owner, 2026-11-21 on #1023; Hermes runs a job's script before its agent,
				// cron/scheduler.py:2232-2250): the owner's own accounts the Bot may use, and only their reads.
				return agent{
					name: fmt.Sprintf("bot %s in read routine %s", token.Bot, token.Routine), coordinator: true,
					bot: token.Bot, routine: token.Routine, key: "r-" + token.Routine, readRun: true, readLive: true,
					ownerReadOnly: bot.ReadsOwnerAccountsOnly(),
					may:           bot.MayUse, offered: bot.MayUse, botSwitches: bot.ToolSwitches(),
					scope:       func(label string) superset.Scope { return superset.ScopeOf(bot, label) },
					githubRepos: githubReposOf(bot),
				}, nil
			}

			return agent{
				name: fmt.Sprintf("bot %s in routine %s", token.Bot, token.Routine), coordinator: true,
				key: "r-" + token.Routine, ownerReadOnly: bot.ReadsOwnerAccountsOnly(),
				may:         func(c orchestration.Connection) bool { return !c.User() && bot.MayUse(c) },
				scope:       func(label string) superset.Scope { return superset.ScopeOf(bot, label) },
				githubRepos: githubReposOf(bot),
			}, nil
		}

		// A pi's own token (issue #260): what the coordinator gets, and the chat it is bound to. Its ID is its
		// coordinator token's, which every chat's pi shares, so its tab is its chat's: a chat has one Bot and
		// one pi at a time, and the pi that follows goes on in the same tab.
		readRun, err := s.store.ReadRun(r.Context(), token.Chat)
		if err != nil {
			return agent{}, err
		}

		// A read run's chat reads the owner's accounts only while its run goes (issue #1071): its pi's token lives
		// while pi idles in the chat, and its rights end with the run, as the run's script's token does.
		readLive := false

		if readRun {
			run, err := s.store.RoutineRunOf(r.Context(), token)
			if err != nil {
				return agent{}, err
			}

			readLive = run != ""
		}

		return agent{
			name: fmt.Sprintf("bot %s in chat %s", token.Bot, token.Chat), coordinator: true, chatID: token.Chat,
			bot: token.Bot, key: "b-" + token.Chat, may: s.botMay(r.Context(), bot, token.Chat, readLive),
			readRun: readRun, readLive: readLive,
			ownerReadOnly: bot.ReadsOwnerAccountsOnly(),
			offered:       bot.MayUse,
			botSwitches:   bot.ToolSwitches(),
			botRow:        bot,
			scope:         func(label string) superset.Scope { return superset.ScopeOf(bot, label) },
			githubRepos:   githubReposOf(bot),
		}, nil
	default:
		return agent{}, errNoCredential
	}
}

// botMay is what a Bot's pi in a chat may use: what its Bot may, and the
// owner's own sign-in on the owner's turn in that chat (issues #468,
// #618), or in an owner-marked read run while it goes (#956, #1071). The turn is read once a request, when a user
// Connection is asked about. A turn that cannot be read is not his.
func (s *Server) botMay(ctx context.Context, bot orchestration.Bot, chatID string, readRun bool,
) func(orchestration.Connection) bool {
	var asked, ownerTurn bool

	return func(c orchestration.Connection) bool {
		if !bot.MayUse(c) {
			return false
		}

		if readRun || !c.User() {
			return true
		}

		if !asked {
			asked = true

			var err error
			if ownerTurn, err = s.store.OwnerTurn(ctx, chatID); err != nil {
				s.logger.ErrorContext(ctx, "whose turn a chat is could not be read",
					slog.String("event", "agentapi.failed"), slog.String("chat", chatID),
					slog.String("error", err.Error()))

				ownerTurn = false
			}
		}

		return ownerTurn
	}
}

// Caller says who a request's credential belongs to, for the service proxy
// (issue #154), which serves the same agents by the same rules.
func (s *Server) Caller(r *http.Request) (serviceproxy.Caller, error) {
	a, err := s.authenticate(r)
	if err != nil {
		return serviceproxy.Caller{}, err
	}

	return a.proxyCaller(), nil
}

// May reports whether the request's agent may use a Connection through the
// service proxy's tunnel, a request it writes itself. One its Bot reaches only
// part of is refused (issue #562): only the Superset reads, which apply the
// scope, use it.
func (s *Server) May(ctx context.Context, r *http.Request, integration, label string) (bool, error) {
	a, err := s.authenticate(r)
	if err != nil {
		return false, nil //nolint:nilerr // No credential, no Connection: the caller is refused, not failed.
	}

	if integration == serviceproxy.SupersetID && a.scopeOf(label).Limited {
		return false, nil
	}

	allowed, err := s.allowed(ctx, a, integration)
	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(allowed, func(c orchestration.Connection) bool { return c.Label == label }), nil
}

func (s *Server) allowed(ctx context.Context, a agent, integration string) ([]orchestration.Connection, error) {
	return s.connectionsBy(ctx, integration, a.may)
}

// offeredTo are the Connections an agent's tools are listed for, whoever's turn it is (issue #748).
func (s *Server) offeredTo(ctx context.Context, a agent, integration string) ([]orchestration.Connection, error) {
	if a.offered == nil {
		return s.allowed(ctx, a, integration)
	}

	return s.connectionsBy(ctx, integration, a.offered)
}

func (s *Server) connectionsBy(ctx context.Context, integration string, keep func(orchestration.Connection) bool,
) ([]orchestration.Connection, error) {
	all, err := s.store.ConnectionsOf(ctx, integration)
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(all, func(c orchestration.Connection) bool { return !keep(c) }), nil
}

// allowedOf is what an agent may use for a tool: the Connections of its Integration, or, for a tool of a kind of
// git host (glab, issue #740), those of every host of that kind.
func (s *Server) allowedOf(ctx context.Context, a agent, integration string, def agenttool.Def,
) ([]orchestration.Connection, error) {
	if def.HostKind == "" {
		return s.allowed(ctx, a, integration)
	}

	hosts, err := s.store.ListGitHosts(ctx)
	if err != nil {
		return nil, err
	}

	var out []orchestration.Connection

	for _, h := range hosts {
		if string(h.Kind) != def.HostKind {
			continue
		}

		allowed, err := s.allowed(ctx, a, h.Host)
		if err != nil {
			return nil, err
		}

		out = append(out, allowed...)
	}

	return out, nil
}

func (s *Server) connections(w http.ResponseWriter, r *http.Request) {
	a, err := s.authenticate(r)
	if err != nil {
		refuse(w, http.StatusUnauthorized, err.Error())

		return
	}

	integration := r.URL.Query().Get("integration")

	// A tool that will not run without the id of its app is told it with each account: a Lark app's id, which
	// is not a secret. Each Connection is an app of its own (issue #311), as OpenClaw's tool takes the app of
	// the account it acts as (extensions/feishu/src/tool-account.ts).
	def, _ := agenttool.Of(integration)

	allowed, err := s.allowedOf(r.Context(), a, integration, def)
	if err != nil {
		s.fail(w, r, err)

		return
	}

	out := agenttool.ConnectionList{Data: make([]agenttool.Connection, 0, len(allowed))}
	for _, c := range allowed {
		conn := agenttool.Connection{Label: c.Label, Account: c.Account, User: c.User()}
		if def.HostKind != "" {
			conn.Host = c.Integration
		}

		if def.ClientEnv != "" {
			conn.ClientID = c.AppID
		}

		// What the account cannot do at the service, so that the agent is told before it tries (issue #567).
		for _, no := range serviceproxy.CannotOf(c.Integration, c.Access) {
			conn.Cannot = append(conn.Cannot, agenttool.Cannot{
				Action: no.Action.ID, Service: no.Action.Service, Name: no.Action.Name, Reason: no.Reason,
			})
		}

		out.Data = append(out.Data, conn)
	}

	answer(w, out)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	a, err := s.authenticate(r)
	if err != nil {
		refuse(w, http.StatusUnauthorized, err.Error())

		return
	}
	if a.readRun {
		refuse(w, http.StatusForbidden, agenttool.ReadRunRefusal)

		return
	}

	var asked agenttool.TokenRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&asked); err != nil ||
		asked.Integration == "" || asked.Label == "" {
		refuse(w, http.StatusBadRequest, "name the account as an integration and a label")

		return
	}

	allowed, err := s.allowed(r.Context(), a, asked.Integration)
	if err != nil {
		s.fail(w, r, err)

		return
	}

	if !slices.ContainsFunc(allowed, func(c orchestration.Connection) bool { return c.Label == asked.Label }) {
		// The same answer whether the account does not exist or was not given: an agent learns nothing of
		// accounts it may not use.
		refuse(w, http.StatusForbidden, fmt.Sprintf("this agent was not given %s:%s", asked.Integration, asked.Label))

		return
	}

	// An Integration that goes through the service proxy hands no token to an agent: its tool is given a
	// placeholder and the proxy adds the token (issue #154). The owner's own token still gets one, as it can
	// read the vault.
	if _, proxied := serviceproxy.CatalogIn(r.Context(), s.store, asked.Integration); proxied && !a.owner {
		refuse(w, http.StatusForbidden, fmt.Sprintf("no token of %s is handed to an agent: its tool goes through "+
			"the service proxy. Run the tool as the guide says", asked.Integration))

		return
	}

	token, err := s.tokens(r.Context(), asked.Integration, asked.Label)
	if err != nil {
		s.fail(w, r, err)

		return
	}

	// What was handed out, to whom, and never the token.
	s.logger.InfoContext(r.Context(), "an agent got an account's token",
		slog.String("event", "agentapi.token"), slog.String("agent", a.name),
		slog.String("connection", orchestration.Use(asked.Integration, asked.Label)))

	w.Header().Set("Cache-Control", "no-store")
	answer(w, agenttool.TokenResponse{
		AccessToken: token.AccessToken, ExpiresAt: token.ExpiresAt, ClientID: token.ClientID,
	})
}

// runBrowser runs one of the browser's tools in the agent's own tab.
func (s *Server) runBrowser(w http.ResponseWriter, r *http.Request, a agent, asked agenttool.BrowserCall) {
	// A screenshot to be saved on the agent's machine is sent whole, up to 64 MiB, which takes longer than the
	// server's write timeout over a slow link, as an image generate_image makes does (images.go, issue #1059).
	if browser.SendsWhole(asked.Tool, asked.Arguments) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	}

	result, err := s.browser.Call(r.Context(), a.key, asked.Tool, asked.Arguments)
	if err != nil {
		s.failBrowser(w, r, err)

		return
	}

	// Which agent used which tool, and never what it typed or read.
	s.logger.InfoContext(r.Context(), "an agent used the browser",
		slog.String("event", "agentapi.browser_call"), slog.String("agent", a.name),
		slog.String("tool", asked.Tool))

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	// The agent got a cut answer, or none: said here, since the answer can no longer say it.
	if _, err := w.Write(result); err != nil {
		s.logger.WarnContext(r.Context(), "the browser's answer could not be written",
			slog.String("event", "agentapi.browser_answer_failed"), slog.String("agent", a.name),
			slog.String("tool", asked.Tool), slog.Int("bytes", len(result)), slog.String("error", err.Error()))
	}
}

// failBrowser answers an error of the browser: a call the agent made wrongly
// says how, a browser that cannot be used says why, anything else is logged
// and not told.
func (s *Server) failBrowser(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, browser.ErrNoSuchTool):
		refuse(w, http.StatusNotFound, err.Error())
	case errors.Is(err, browser.ErrBadArguments):
		refuse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, browser.ErrUnavailable):
		s.logger.WarnContext(r.Context(), "the browser was not available",
			slog.String("event", "agentapi.browser_unavailable"), slog.String("error", err.Error()))
		refuse(w, http.StatusServiceUnavailable, err.Error())
	default:
		s.fail(w, r, err)
	}
}

// fail answers an error of the store or the vault's wiring. A Connection
// that must sign in again says so; anything else is logged and not told. A
// request its own client canceled, failing with that cancel, is logged at
// DEBUG and not answered, as the client API leaves a page that left
// (clientapi/errors.go writeError) and as Coder checks both
// (coderd/exp_chats.go:224; issue #1625).
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, orchestration.ErrConflict) || errors.Is(err, orchestration.ErrNotFound) {
		refuse(w, http.StatusConflict, err.Error())

		return
	}

	if errors.Is(r.Context().Err(), context.Canceled) && errors.Is(err, context.Canceled) {
		s.logger.DebugContext(r.Context(), "the client canceled the request", slog.String("event", "agentapi.failed"),
			slog.String("error", err.Error()))

		return
	}

	s.logger.ErrorContext(r.Context(), "the agent API failed", slog.String("event", "agentapi.failed"),
		slog.String("error", err.Error()))
	refuse(w, http.StatusInternalServerError, "the control plane could not answer; try again")
}

func answer(w http.ResponseWriter, body any) { write(w, http.StatusOK, body) }

func refuse(w http.ResponseWriter, status int, message string) {
	write(w, status, map[string]string{"message": message})
}

// write sends one JSON answer. A body that cannot be encoded is this
// package's own mistake and answers 500; a client that stopped reading is
// not something to act on.
func write(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		status, raw = http.StatusInternalServerError, []byte(`{"message":"the answer could not be written"}`)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
