// Package controlplane assembles the control plane: its configuration, its
// SQLite database, its HTTP server with the node API, the scheduler loop, and
// the owner's commands. The parts that make it useful (orchestration, vault,
// coordinator, channels, policy) are packages under this tree.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browser/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browsertake"
	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	larkchannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/lark"
	wachannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/controlplane/connproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	gatewayegress "github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/lookaround"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/phone"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/controlplane/selfupdate"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/takes"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos"
	"github.com/kl3inIT/hypomnema/internal/controlplane/webpush"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

const (
	binary    = "hypomnema"
	envPrefix = "HYPOMNEMA"
)

// larkIntegration is the Integration of the owner's Lark sign-in.
const larkIntegration = "lark"

// Config is the control plane's configuration, read from the environment.
type Config struct {
	HTTPAddr string
	Log      platform.LogConfig
	Database sqlite.Config
	// CoordinatorCommand starts pi for a chat id appended to it, from
	// HYPOMNEMA_COORDINATOR_COMMAND as a JSON array; empty: no coordinator.
	CoordinatorCommand []string
	// BotFilesCommand answers a question about a Bot's folder (issue #255),
	// from HYPOMNEMA_BOT_FILES_COMMAND as a JSON array, such as [sudo -n -u
	// coordinator /usr/local/bin/hypomnema files serve --root DIR]; empty:
	// the Bots' folders are not shown.
	BotFilesCommand []string
	// CoordinatorToken is the name of the coordinator token pi's runs belong
	// to, from HYPOMNEMA_COORDINATOR_TOKEN; the setup script makes it as
	// pi-coordinator. Each pi is given a token of its own made under it,
	// bound to its chat and Bot (issue #260): the Runs it creates are this
	// token's.
	CoordinatorToken string
	// RoutineCommand runs a script Routine for the Bot's name and the
	// Routine's id appended to it, from HYPOMNEMA_ROUTINE_COMMAND as a JSON
	// array; empty: a script Routine's run fails, saying so (issue #211).
	RoutineCommand []string
	// ChatRmCommand removes what pi kept for a deleted chat on this machine,
	// its run/ folder and its sessions, for the chat's id appended to it
	// (issue #484), from HYPOMNEMA_CHAT_RM_COMMAND as a JSON array, such as
	// [sudo -n -u coordinator /usr/local/bin/hypomnema-chat-rm]; empty: a
	// deleted chat's files there stay, and the deletion says so.
	ChatRmCommand []string
	// BackgroundCommand runs a Bot's background commands as systemd user units of the coordinator user (issue
	// #1084), with the launcher's arguments appended, from HYPOMNEMA_BACKGROUND_COMMAND as a JSON array, such as
	// [sudo -n -u coordinator /usr/local/bin/hypomnema-background]. Unset, it is the coordinator's launcher's
	// command with hypomnema-background beside hypomnema-pi, which setup-coordinator.sh installs together under one
	// sudoers rule, so an update needs no new line in the env (backgroundBeside). Empty: a background command is
	// refused, saying so.
	BackgroundCommand []string
	// Node runs the Zalo bridge (issue #657), from HYPOMNEMA_NODE; empty is the machine's Node the coordinator's
	// setup installs (zalo.DefaultNode).
	Node string
	// VaultKeys holds the vault's root keys, from HYPOMNEMA_VAULT_KEYS (a
	// comma-separated list of id:base64 entries) and
	// HYPOMNEMA_VAULT_ACTIVE_KEY_ID; nil: the vault is not configured.
	VaultKeys *vault.Keyring
	// PublicURL is the control plane's URL as nodes reach it, from
	// HYPOMNEMA_PUBLIC_URL; empty: the install script names the host it was
	// asked at.
	PublicURL string
	// NodeReleaseURL is where the install script downloads the node from,
	// from HYPOMNEMA_NODE_RELEASE_URL; empty: the latest GitHub release.
	NodeReleaseURL string
	// CodexIssuer is the authorization server Codex accounts log in at, from
	// HYPOMNEMA_CODEX_ISSUER; empty: OpenAI's. Tests name their own.
	CodexIssuer string
	// CodexBaseURL is the backend the gateway serves a Codex subscription
	// from, from HYPOMNEMA_CODEX_BASE_URL; empty: ChatGPT's. Tests name their own.
	CodexBaseURL string
	// ClaudeBaseURL is the Anthropic Messages backend the gateway serves a
	// Claude subscription from, from HYPOMNEMA_CLAUDE_BASE_URL; empty:
	// Anthropic's. Tests name their own.
	ClaudeBaseURL string
	// Claude configures the Claude login's OAuth hosts, from
	// HYPOMNEMA_CLAUDE_AUTH_BASE / _TOKEN_BASE / _PROFILE_BASE; empty:
	// Anthropic's. Tests name their own.
	Claude subscription.ClaudeOptions
	// AntigravityBaseURL is the Cloud Code host the gateway serves an
	// Antigravity subscription from, from HYPOMNEMA_ANTIGRAVITY_BASE_URL;
	// empty: Google's daily host. Tests name their own.
	AntigravityBaseURL string
	// Antigravity configures the Antigravity login: the OAuth secret of the
	// IDE's client, from HYPOMNEMA_ANTIGRAVITY_CLIENT_SECRET, which is never
	// in the source; empty: no Antigravity account can be logged in or
	// refreshed. Tests set its addresses.
	Antigravity subscription.AntigravityOptions
	// Qoder are the origins Qoder is reached at (issue #1736); zero: its international deployment. Tests name their
	// own, since adding a Qoder account reads its list at once (issue #1752).
	Qoder qoder.Endpoints
	// EgressIPURL is the endpoint the accounts page asks through a node to show the address Anthropic would see
	// (issue #1825), from HYPOMNEMA_EGRESS_IP_URL; empty: the resolver's default (api.ipify.org).
	EgressIPURL string
	// BrowserDir holds the browser every agent shares (issue #193): its
	// programs, its profile with the owner's sign-ins, and its sockets. From
	// HYPOMNEMA_BROWSER_DIR; empty: `browser` beside the database.
	BrowserDir string
	// MeetingsDir holds the meetings' recordings (issue #721), from HYPOMNEMA_MEETINGS_DIR; empty: `meetings`
	// beside the database, as the browser's folder.
	MeetingsDir string
	// BrowserOff gives no agent the shared browser, from HYPOMNEMA_BROWSER=0
	// (issue #212). Agents have it otherwise, as T3 Code's and OpenMausBot's
	// have theirs unless a setting turns it off.
	BrowserOff bool
	// BrowserNoSandbox runs Chrome without its sandbox, from
	// HYPOMNEMA_BROWSER_SANDBOX=0. Nothing else turns the sandbox off.
	BrowserNoSandbox bool
	// BrowserAllow lists the private destinations the shared browser may
	// reach (issue #202), from HYPOMNEMA_BROWSER_ALLOW: entries such as
	// `10.0.0.5`, `192.168.1.0/24` or `10.0.0.5:8080`, separated by commas.
	// Empty: the public internet only.
	BrowserAllow egress.Allow
	// BrowserLanguage is the language the shared browser's pages are told,
	// from HYPOMNEMA_BROWSER_LANG, else the control plane's locale (issue
	// #540; browser.Language).
	BrowserLanguage string
	// BrowserTimeZone is the zone the shared browser tells time in, from
	// HYPOMNEMA_BROWSER_TIMEZONE, else the control plane's TZ (browser.TimeZone).
	BrowserTimeZone string
	// FFmpegOff installs no ffmpeg at start, from HYPOMNEMA_FFMPEG=0: for tests and a control plane that makes no
	// videos, as BrowserOff is for the browser. It is installed otherwise (issue #818, row 9).
	FFmpegOff bool
	// YtDlpOff installs no yt-dlp, from HYPOMNEMA_YTDLP=0: for tests, as FFmpegOff. It is installed otherwise, for
	// YouTube's and TikTok's listening reads (issue #1374).
	YtDlpOff bool
	// ListeningReviewModel is the gateway chat model social listening's semantic pass scores its shortlist and
	// reviews its clusters with, from HYPOMNEMA_LISTENING_REVIEW_MODEL; ListeningReadModel the one it reads the final
	// items in full with, from HYPOMNEMA_LISTENING_READ_MODEL (issue #1306). `off` keeps that step deterministic;
	// empty: listening.DefaultReviewModel and listening.DefaultReadModel.
	ListeningReviewModel string
	ListeningReadModel   string
	// PprofAddr serves Go's profiles (net/http/pprof) on a listener of its
	// own (issue #586), from HYPOMNEMA_PPROF_ADDR, such as 127.0.0.1:6060, as
	// Coder's --pprof-address; only a loopback address is taken. Empty: no
	// profiler.
	PprofAddr string
}

// LoadConfig reads the configuration and reports every problem at once.
func LoadConfig(getenv func(string) string) (Config, error) {
	env := platform.NewEnv(getenv)
	cfg := Config{
		HTTPAddr: env.String(envPrefix+"_HTTP_ADDR", "127.0.0.1:8080"),
		Log:      env.Log(envPrefix),
		Database: sqlite.FromEnv(env, envPrefix),

		PublicURL:          strings.TrimSuffix(env.String(envPrefix+"_PUBLIC_URL", ""), "/"),
		NodeReleaseURL:     env.String(envPrefix+"_NODE_RELEASE_URL", ""),
		CodexIssuer:        env.String(envPrefix+"_CODEX_ISSUER", ""),
		CodexBaseURL:       env.String(envPrefix+"_CODEX_BASE_URL", ""),
		ClaudeBaseURL:      env.String(envPrefix+"_CLAUDE_BASE_URL", ""),
		EgressIPURL:        env.String(envPrefix+"_EGRESS_IP_URL", ""),
		AntigravityBaseURL: env.String(envPrefix+"_ANTIGRAVITY_BASE_URL", ""),
		Claude: subscription.ClaudeOptions{
			AuthBase:    env.String(envPrefix+"_CLAUDE_AUTH_BASE", ""),
			TokenBase:   env.String(envPrefix+"_CLAUDE_TOKEN_BASE", ""),
			ProfileBase: env.String(envPrefix+"_CLAUDE_PROFILE_BASE", ""),
		},
		Antigravity: subscription.AntigravityOptions{
			ClientSecret: env.String(envPrefix+"_ANTIGRAVITY_CLIENT_SECRET", ""),
		},
		BrowserDir:       env.String(envPrefix+"_BROWSER_DIR", ""),
		MeetingsDir:      env.String(envPrefix+"_MEETINGS_DIR", ""),
		BrowserOff:       env.String(envPrefix+"_BROWSER", "1") == "0",
		BrowserNoSandbox: env.String(envPrefix+"_BROWSER_SANDBOX", "1") == "0",
		BrowserLanguage:  browser.Language(env.String(envPrefix+"_BROWSER_LANG", ""), getenv),
		BrowserTimeZone:  browser.TimeZone(env.String(envPrefix+"_BROWSER_TIMEZONE", ""), getenv),
		PprofAddr:        env.String(envPrefix+"_PPROF_ADDR", ""),
		FFmpegOff:        env.String(envPrefix+"_FFMPEG", "1") == "0",
		YtDlpOff:         env.String(envPrefix+"_YTDLP", "1") == "0",

		ListeningReviewModel: env.String(envPrefix+"_LISTENING_REVIEW_MODEL", ""),
		ListeningReadModel:   env.String(envPrefix+"_LISTENING_READ_MODEL", ""),
	}

	if cfg.BrowserDir == "" {
		cfg.BrowserDir = filepath.Join(filepath.Dir(cfg.Database.Path), "browser")
	}

	if cfg.MeetingsDir == "" {
		cfg.MeetingsDir = filepath.Join(filepath.Dir(cfg.Database.Path), "meetings")
	}

	cfg.CoordinatorToken = env.String(envPrefix+"_COORDINATOR_TOKEN", "pi-coordinator")

	var cmdErr error
	if raw := env.String(envPrefix+"_COORDINATOR_COMMAND", ""); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.CoordinatorCommand); err != nil || len(cfg.CoordinatorCommand) == 0 {
			cmdErr = fmt.Errorf("%s_COORDINATOR_COMMAND is not a JSON array of strings", envPrefix)
		}
	}

	if raw := env.String(envPrefix+"_BOT_FILES_COMMAND", ""); raw != "" && cmdErr == nil {
		if err := json.Unmarshal([]byte(raw), &cfg.BotFilesCommand); err != nil || len(cfg.BotFilesCommand) == 0 {
			cmdErr = fmt.Errorf("%s_BOT_FILES_COMMAND is not a JSON array of strings", envPrefix)
		}
	}

	if raw := env.String(envPrefix+"_ROUTINE_COMMAND", ""); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.RoutineCommand); err != nil || len(cfg.RoutineCommand) == 0 {
			cmdErr = errors.Join(cmdErr, fmt.Errorf("%s_ROUTINE_COMMAND is not a JSON array of strings", envPrefix))
		}
	}

	if raw := env.String(envPrefix+"_CHAT_RM_COMMAND", ""); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.ChatRmCommand); err != nil || len(cfg.ChatRmCommand) == 0 {
			cmdErr = errors.Join(cmdErr, fmt.Errorf("%s_CHAT_RM_COMMAND is not a JSON array of strings", envPrefix))
		}
	}

	if raw := env.String(envPrefix+"_BACKGROUND_COMMAND", ""); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.BackgroundCommand); err != nil || len(cfg.BackgroundCommand) == 0 {
			cmdErr = errors.Join(cmdErr, fmt.Errorf("%s_BACKGROUND_COMMAND is not a JSON array of strings", envPrefix))
		}
	} else {
		cfg.BackgroundCommand = backgroundBeside(cfg.CoordinatorCommand)
	}

	cfg.Node = env.String(envPrefix+"_NODE", "")

	keys, keysErr := vault.ParseKeyring(getenv(envPrefix+"_VAULT_KEYS"), getenv(envPrefix+"_VAULT_ACTIVE_KEY_ID"))
	cfg.VaultKeys = keys

	allow, allowErr := egress.ParseAllow(strings.Split(env.String(envPrefix+"_BROWSER_ALLOW", ""), ","))
	if allowErr != nil {
		allowErr = fmt.Errorf("%s_BROWSER_ALLOW: %w", envPrefix, allowErr)
	}

	cfg.BrowserAllow = allow

	var pprofErr error
	if cfg.PprofAddr != "" {
		if err := loopbackAddr(cfg.PprofAddr); err != nil {
			pprofErr = fmt.Errorf("%s_PPROF_ADDR: %w", envPrefix, err)
		}
	}

	if err := errors.Join(env.Err(), cmdErr, keysErr, allowErr, pprofErr); err != nil {
		return Config{}, fmt.Errorf("configuration: %w", err)
	}

	return cfg, nil
}

// Migrate brings the database schema up to this binary's version.
func Migrate(ctx context.Context, cfg Config, stdout io.Writer) error {
	logger := platform.NewLogger(stdout, cfg.Log, binary)

	db, err := sqlite.Open(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // Closing at exit; nothing is left to report it to.

	if err := orchestration.Migrate(ctx, db); err != nil {
		return err
	}

	logger.InfoContext(ctx, "database migrated", slog.String("path", cfg.Database.Path))

	return nil
}

// Serve runs the control plane until ctx is canceled. It refuses a database
// whose schema is not this binary's; `hypomnema migrate` fixes that.
func Serve(ctx context.Context, cfg Config, stdout io.Writer) error {
	// The values agents read from the vault are masked in the log, the chats, the transcripts and the tools'
	// answers (issue #1785).
	mask := secretmask.New()
	logger := slog.New(mask.Handler(platform.NewLogger(stdout, cfg.Log, binary).Handler()))

	pool, err := sqlite.OpenDB(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer pool.Close() //nolint:errcheck // Closing at shutdown; nothing is left to report it to.

	db, readDB := pool.WriteDB(), pool.ReadDB()

	if err := orchestration.CheckSchema(ctx, db); err != nil {
		return err
	}

	// The gateway keys of a deleted chat or Bot, a revoked coordinator token and a removed node end in its
	// transaction, written by the gateway (issues #405, #996).
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithReadDB(readDB),
		orchestration.WithGatewayKeys(modelgateway.Revocations{}), orchestration.WithSecretMask(mask),
		orchestration.WithVaultMaskVersionCleanup(vault.DestroyUnusedMaskVersionsTx))
	publishBuiltinSkills(ctx, svc, logger)

	// The scheduler runs while the server does; if it fails, the server stops.
	ctx, bg := newLifecycleRunner(ctx, logger)
	defer bg.Stop()

	mux := http.NewServeMux()
	platform.RegisterHealth(mux, sqlite.Ready(readDB), logger)
	referrers := secretReferrers(svc)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, cfg.VaultKeys, referrers).WithReadDB(readDB)
	svc.WithShareVault(secrets.Copies())
	maskReadSecrets(ctx, svc, secrets, mask, logger)

	// The account each git host token belongs to is read at its host once, so workers commit as it (issue #991).
	tokens := connections{svc: svc, vault: secrets, identities: &gitIdentities{
		ways: &connproxy.Transports{
			Direct: connproxy.NewTransport(identityTimeout),
			New:    func() *http.Transport { return connproxy.NewTransport(identityTimeout) },
		},
		logger: logger,
	}}
	// The owner's GitHub App (issue #1262): its installations' tokens stand in for the owner's on the repositories
	// it is installed on, and its events end the waits for CI.
	app := githubapp.New(svc, secrets, cfg.PublicURL, &http.Client{Timeout: 30 * time.Second}, logger).
		WithRoutineEvents(func(ctx context.Context, ev routinestore.IncomingEvent) error {
			_, err := svc.TriggerRoutineEvent(ctx, ev)

			return err
		})
	tokens.app = app
	// GitHub's deliveries, signed with the App's secret, which is their only credential.
	mux.HandleFunc("POST "+githubapp.EventsPath, app.ServeEvents)
	sshKey := &gitSSHKey{vault: secrets}
	// Web Push (issue #1047): what waits on the owner is pushed to his devices, signed with a key kept in the vault.
	pusher := webpush.New(webpush.Config{
		Store: svc, Keys: webpush.NewKeys(secrets), PublicURL: cfg.PublicURL, Logger: logger,
	})

	integrations, checkAccess, closeMessaging, err := initMessaging(ctx, cfg, svc, secrets, mux, logger)
	if err != nil {
		return err
	}
	defer closeMessaging()

	machineMgr := machineManager(svc, secrets, awsRoles(integrations), cfg.PublicURL, logger)
	mux.Handle("GET "+nodeapi.PathInstallScript, nodeapi.InstallScript(cfg.PublicURL, cfg.NodeReleaseURL))

	gw := initGateway(ctx, cfg, pool, svc, secrets, logger)
	bg.Track(gw.limitHistoryDone)

	// The fleet's agent CLIs (issue #919): looked up hourly; nodes follow them only once the owner turns it on.
	clis := agentclis.New(agentclis.Config{DB: db, Logger: logger})
	if err := clis.KeepPins(ctx); err != nil {
		logger.WarnContext(ctx, "the agent CLIs' pins are not kept", slog.String("error", err.Error()))
	}

	// Sync embedded coordinator launchers/extensions and versioned pi at startup when writable (issue #1813).
	coordSync := newCoordinatorSyncBridge(cfg, clis, logger)
	coordSync.SyncAtStartup(ctx)

	bg.Track(clis.Start(ctx))

	nodes := nodeapi.New(svc, logger).WithHostTokens(tokens.Credential).WithGitHubApp(app.OfferIdentity).
		WithModelKeys(gw.workerKeys.Key).
		WithModelSizes(gw.workerKeys.Sizes).WithAgyCredentials(gw.subscriptions.AgyCredentials).
		WithAgentKeys(gw.workerKeys.AgentKey).WithTools(integrations.Tools).WithAgentCLIs(clis).
		WithReleaseURL(cfg.NodeReleaseURL).
		WithWorkerUsage(workerUsage{gateway: gw.gateway, providerOf: egressProviderOf(svc)}.Record)
	nodes.Register(mux)
	svc.WithCheckpointRPC(nodes)
	svc.WithWorktreeDiffRPC(nodes)
	// The node egress pool (issue #1825): the resolver over the accounts and nodes, the tunnel nodeapi holds, and
	// the loopback proxy the Bun-only OpenCode Free relay dials. The listener is on 127.0.0.1, never a node.
	relayProxy, err := gatewayegress.NewRelayProxy(ctx, nodes)
	if err != nil {
		return err
	}
	defer relayProxy.Close(ctx) //nolint:errcheck // Closing at shutdown.
	egressResolver := gatewayegress.New(svc, nodes, egressProviderOf(svc), platform.SystemClock{}, cfg.EgressIPURL)
	gw.subscriptions.WithEgress(egressAccountDialer{resolver: egressResolver})
	// Antigravity's turns and quota through agy on the nodes (issue #1867), while its provider's mode is agy.
	agy := agyNodes{svc: svc, nodes: nodes}
	gw.subscriptions.WithAgyUsage(agyUsage{
		agyNodes: agy, subs: gw.subscriptions, providerOf: egressProviderOf(svc), logger: logger,
	})
	// One API for every agent's tools: a worker with its Dispatch's key, the coordinator with its token.
	agents := agentapi.New(svc, func(ctx context.Context, id, label string) (agentapi.Token, error) {
		token, err := integrations.Token(ctx, id, label)

		return agentapi.Token{
			AccessToken: token.AccessToken, ExpiresAt: token.ExpiresAt, ClientID: token.ClientID,
		}, err
	}, logger).WithSecrets(agentSecrets{vault: secrets, svc: svc, mask: mask}, mask)
	// A worker's offer names the tools it gets, for the "Tools" block of its rules (issue #723).
	nodes.WithToolNames(agents.WorkerTools)

	media, closeMedia, err := initMedia(ctx, cfg, pool, svc, secrets, gw.gateway, nodes, machineMgr, agents, logger)
	if err != nil {
		return err
	}
	defer closeMedia()

	agents.Register(mux)

	proxyInbox, err := initServiceProxyAndInbox(svc, integrations, tokens, app, agents, checkAccess, mux, logger)
	if err != nil {
		return err
	}

	gatewayServer := modelgateway.NewServer(gw.gateway, logger, modelgateway.Config{
		ChatFallbacks: svc.ChatFallbacks,
		Subscriptions: gatewayAccounts{subs: gw.subscriptions}, CodexBaseURL: cfg.CodexBaseURL,
		ClaudeBaseURL:      cfg.ClaudeBaseURL,
		AntigravityBaseURL: cfg.AntigravityBaseURL,
		Qoder:              cfg.Qoder,
		Web:                media.webSearch,
		Speech:             media.voice,
		Egress:             egressResolver,
		EgressRelayProxy:   relayProxy.URL,
		Agy:                agy,
	})
	gatewayServer.Register(mux)
	// The subscriptions the owner logged in search too, through the gateway's calls to them (issue #354); the
	// gateway is made after the search it serves, before anything is served.
	media.webSearch.WithSubscriptions(gatewayServer.SubscriptionSearch())

	// No pi outlives the control plane, so a chat's key left from an earlier run has nobody to use it (issue #204).
	if err := gw.gateway.RevokeAllChatKeys(ctx); err != nil {
		return fmt.Errorf("ending the gateway keys of earlier chats: %w", err)
	}

	sup := coordinator.New(svc, coordinator.Config{
		Mask:    mask,
		Command: cfg.CoordinatorCommand,
		Keys:    chatKeys{gateway: gw.gateway, chats: svc, coordinator: cfg.CoordinatorToken},
		Tokens:  botTokens{svc: svc, coordinator: cfg.CoordinatorToken}, Logger: logger,
		Updating:   func() bool { return selfupdate.Updating(filepath.Dir(cfg.Database.Path)) },
		Background: cfg.BackgroundCommand,
	})
	agents.WithBackground(sup)

	// Every worker's and every Bot's pi's web tools, generate_image and speech tools (issues #354, #492, #723), each
	// call recorded on its Dispatch's key or on the key of the chat's running pi; before anything is served.
	agentsWeb := agentWeb{
		worker: modelgateway.WorkerWeb{MeteredWeb: media.metered},
		bot:    modelgateway.BotWeb{MeteredWeb: media.metered, Chats: sup},
	}
	// Social listening (issues #1287, #1290): the owner is told when a source breaks once the Channels below exist.
	var tellListening func(ctx context.Context, b listening.Broken)

	listen := initListening(ctx, cfg, pool, secrets, media, &tellListening, logger)

	agents.WithWeb(agentsWeb).
		WithListening(agentListening{
			svc: listen,
			web: agentsWeb,
			models: agentModels{
				worker: modelgateway.WorkerModels{Server: gatewayServer, Gateway: gw.gateway, Logger: logger},
				bot:    modelgateway.BotModels{Server: gatewayServer, Gateway: gw.gateway, Chats: sup},
			},
		}).
		WithImages(agentImages{
			worker: modelgateway.WorkerImages{Server: gatewayServer, Gateway: gw.gateway, Logger: logger},
			bot:    modelgateway.BotImages{Server: gatewayServer, Gateway: gw.gateway, Chats: sup, Logger: logger},
		}).
		WithAudio(agentAudio{
			worker: modelgateway.WorkerAudio{Speech: media.voice, Gateway: gw.gateway, Logger: logger},
			bot:    modelgateway.BotAudio{Speech: media.voice, Gateway: gw.gateway, Chats: sup, Logger: logger},
		})

	// The Channels (issues #136, #169 and #404): one runtime for every kind, each kind's Channel found in the
	// registry, which refuses a kind given twice; each account's secret is opened from the vault to connect.
	// A WhatsApp Channel is a number of the bot's own (issue #2153), its session in the Channels' own sessions file
	// beside the database, never the owner's whatsapp.db, which only his Integration opens.
	waSessions, err := whatsapp.OpenSessions(ctx, filepath.Join(filepath.Dir(cfg.Database.Path),
		whatsapp.ChannelSessionsFile), logger)
	if err != nil {
		return fmt.Errorf("opening the WhatsApp channels' sessions: %w", err)
	}
	defer waSessions.Close() //nolint:errcheck // Closing at shutdown; nothing is left to report it to.

	registry, err := channels.NewRegistry(larkchannel.LarkChannel{},
		wachannel.New(wachannel.Sessions{Sessions: waSessions}))
	if err != nil {
		return fmt.Errorf("registering the channels: %w", err)
	}

	// A Bot's folder is read for the Files panel and for the files a Bot sends into its chat (issue #312).
	bots := newBotFiles(cfg.BotFilesCommand)
	channelData := channelStore{Service: svc, Store: svc.Channels()}

	runtime := channels.New(channelData, sup, registry, secrets, logger).WithWebURL(cfg.PublicURL).
		WithHearer(modelgateway.ChannelVoice{
			Speech: media.voice, Gateway: gw.gateway, BotOf: chatBot(svc), Logger: logger,
		})
	if bots != nil {
		runtime.WithFiles(bots)
	}

	larkSettings := larkchannel.NewService(channels.NewService(channelData, secrets, runtime))
	whatsAppSettings := wachannel.NewService(channels.NewService(channelData, secrets, runtime), waSessions,
		platform.SystemClock{}, platform.NewID)

	// A node still out of disk after trimming its caches, and its recovery, are told to the owner as a failing
	// Routine is (issue #1017).
	nodes.WithDiskAlerts(tellDiskAlert(svc, runtime, logger))

	// A social listening source that broke is told to him the same way, once until it works again (issue #1290).
	tellListening = tellListeningBroken(svc, runtime, logger)

	alerts, err := initAlerting(svc, integrations, runtime, logger)
	if err != nil {
		return err
	}

	routineRunner := initRoutines(ctx, cfg, svc, integrations, gatewayServer, proxyInbox.proxy,
		sup, runtime, bots, proxyInbox.larkToken, logger)
	// A Bot's pi runs its own Routines with its routines tool, through the same runner (issue #536).
	agents.WithRoutines(routineRunner)

	// Look around (issue #1811): a few times a day, each Bot whose look is on reads what waits on the owner, has the
	// explorer role's chain group and word it with no tool, and suggests up to five next steps in his Inbox. Its
	// hours are read in the Bot's zone, else the control plane's (HYPOMNEMA_BROWSER_TIMEZONE, else TZ, else UTC).
	lookZone, err := orchestration.LookZone(cfg.BrowserTimeZone, nil)
	if err != nil {
		lookZone = time.UTC
	}

	prFollower := tokens.pullRequests(cfg.PublicURL, logger)
	looks := lookaround.New(svc, lookaround.Config{
		Models: gatewayServer, Keys: gw.gateway, Read: prFollower.ReadPullRequest, Owner: runtime, Zone: lookZone,
		Logger: logger,
	})
	agents.WithGitSSHKey(sshKey.Pair)
	agents.WithGitHubApp(app)

	// The meetings (issue #721): a recording heard by the gateway's speech service and written up by the owner's
	// notes model, in the background, both counted on the meetings' gateway key.
	meetingWork, err := meetings.New(meetings.Config{
		Dir: cfg.MeetingsDir, Store: svc.Meetings(), Speech: media.voice, Models: gatewayServer, Usage: gw.gateway,
		Wake: svc.Subscribe, Logger: logger,
	})
	if err != nil {
		return err
	}

	// A Bot reads them with its meetings' tools, to add their actions to the owner's Inbox (issue #1023).
	agents.WithMeetings(meetingWork)

	// A file a Bot's Inbox comment names is its work only when its folder holds it (issue #1206).
	if bots != nil {
		agents.WithBotFiles(bots)
	}

	if err := registerClientAPI(ctx, mux, clientAPIDeps{
		cfg: cfg, svc: svc, secrets: secrets, referrers: referrers, sup: sup, gw: gw, gatewayServer: gatewayServer,
		tokens: tokens, sshKey: sshKey, app: app, machineMgr: machineMgr, nodes: nodes, bots: bots,
		integrations: integrations, proxyInbox: proxyInbox, agents: agents, larkSettings: larkSettings,
		whatsAppSettings: whatsAppSettings, routineRunner: routineRunner, looks: looks, meetingWork: meetingWork,
		media: media, listen: listen,
		clis: clis, coordSync: coordSync, alerts: alerts, egressResolver: egressResolver, pusher: pusher,
		logger: logger,
	}); err != nil {
		return err
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.HTTPAddr, err)
	}

	stopShareViews := startBackgroundLoops(ctx, bg, backgroundLoopDeps{
		cfg: cfg, svc: svc, tokens: tokens, integrations: integrations, gw: gw, machineMgr: machineMgr,
		prFollower: prFollower, sup: sup, listen: listen, alerts: alerts, routineRunner: routineRunner,
		looks: looks, runtime: runtime, meetingWork: meetingWork, media: media, pusher: pusher, app: app,
		agents: agents, coordSync: coordSync, logger: logger,
	})
	defer stopShareViews()

	serveErr := platform.Serve(ctx, ln, mux, logger)

	stopShareViews()
	bg.Stop()

	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return errors.Join(serveErr, cause)
	}

	return serveErr
}

// ownersBrowser is the shared browser as the client API sees it: the owner
// watches its tabs and takes control (issue #219).
type ownersBrowser struct{ *browser.Engine }

func (b ownersBrowser) Watch(ctx context.Context, tab string) (clientapi.BrowserView, error) {
	view, err := b.Engine.Watch(ctx, tab)
	if err != nil {
		return nil, err
	}

	return view, nil
}

// ownersPhone is the phone as the client API sees it: the owner watches it
// and takes it over (issue #417, step 3).
type ownersPhone struct{ *phone.Phone }

func (p ownersPhone) Watch(ctx context.Context) (clientapi.PhoneView, error) {
	view, err := p.Phone.Watch(ctx)
	if err != nil {
		return nil, err
	}

	return view, nil
}

// nodeViews lets the phone open a view of its screen on the node that holds
// it, through the node API.
func nodeViews(nodes *nodeapi.Server) phone.Views {
	return func(ctx context.Context, nodeID string) (phone.ViewEnd, error) {
		end, err := nodes.OpenDeviceView(ctx, nodeID)
		if err != nil {
			return nil, err
		}

		return end, nil
	}
}

// workAlive says whether the work a take was started for goes on (issue
// #817, row 7): a worker's Dispatch until it is settled or its worker exited
// without a report (ReportFinished, ReportExited), a Bot's turn while its
// chat's turn mark is the same (agent_settled, a cut turn and a pi that
// exited clear it). Any other agent's work goes on; its take ends at its
// stop or the phone's end. A store that cannot be read keeps the take.
func workAlive(svc *orchestration.Service, logger *slog.Logger) func(ctx context.Context, work string) bool {
	return func(ctx context.Context, work string) bool {
		switch {
		case strings.HasPrefix(work, agentapi.WorkDispatch):
			d, err := svc.GetDispatch(ctx, strings.TrimPrefix(work, agentapi.WorkDispatch))
			if errors.Is(err, orchestration.ErrNotFound) {
				return false
			}

			if err != nil {
				logger.WarnContext(ctx, "a take's Dispatch could not be read", slog.String("error", err.Error()))

				return true
			}

			return !d.Settled() && d.Status != orchestration.DispatchUnknown &&
				d.Status != orchestration.DispatchStopUnknown
		case strings.HasPrefix(work, agentapi.WorkTurn):
			chat, turn, _ := strings.Cut(strings.TrimPrefix(work, agentapi.WorkTurn), " ")

			now, err := svc.ChatTurn(ctx, chat)
			if err != nil {
				return !errors.Is(err, orchestration.ErrNotFound)
			}

			return turn != "" && now == turn
		default:
			return true
		}
	}
}

// ownerTakes are the takes as the owner reads and deletes them: a take still
// filmed is ended on its node, or in the browser (issue #1189), before its files go, and a take a video is
// being made of is not deleted (issue #818, row 2).
type ownerTakes struct {
	*takes.Store
	phone   *phone.Phone
	browser *browsertake.Recorder
	videos  *videos.Service
}

func (o ownerTakes) Delete(ctx context.Context, id string) error {
	busy, err := o.videos.TakeInWork(ctx, id)
	if err != nil {
		return err
	}

	if busy {
		return fmt.Errorf("%w: a video of take %s is being made; delete the take once it is made",
			orchestration.ErrConflict, id)
	}

	o.phone.EndTake(ctx, id)
	o.browser.End(ctx, id)

	return o.Store.Delete(id)
}

// Thumbnail is an available take's first frame, made with the videos' ffmpeg (issue #818, row 12).
func (o ownerTakes) Thumbnail(ctx context.Context, id string) (string, error) {
	return o.Store.Thumbnail(ctx, id, o.videos.FirstFrame)
}

// nodeTerminals lets the client API reach a node for a terminal through the
// node API, which holds the nodes' connections.
func nodeTerminals(nodes *nodeapi.Server) clientapi.Terminals {
	return func(ctx context.Context, nodeID, sessionID string, rows, cols int) (clientapi.TerminalEnd, error) {
		end, err := nodes.OpenTerminal(ctx, nodeID, sessionID, rows, cols)
		if err != nil {
			return nil, err
		}

		return end, nil
	}
}

// nodeSudo reads a node's sudo password from the vault: the secret
// sudo-<node>, its value. A node with none, or with a name no secret may
// have, gets none, and its sudo asks for a terminal as it would.
func nodeSudo(secrets *vault.Service) agentapi.SudoPassword {
	return func(ctx context.Context, n orchestration.Node) (string, error) {
		opened, err := secrets.Open(ctx, NodeSudoSecret(n.Name))

		switch {
		case errors.Is(err, vault.ErrNotFound), errors.Is(err, vault.ErrNotConfigured):
			return "", nil
		case err != nil:
			return "", err
		default:
			return opened.Payload[vault.KeyValue], nil
		}
	}
}

// NodeSudoSecret is the name of the secret that holds a node's sudo password.
func NodeSudoSecret(node string) string { return "sudo-" + strings.ToLower(node) }

// publishBuiltinSkills puts the skills this binary gives every agent kind
// (pdf) into the skills store as this release's revision (issue
// #492). A failure is logged and the control plane serves on, as Codex goes
// on when it cannot install its system skills (ext/skills/src/host_service.rs,
// ensure_system_skills_installed): the store keeps the last release's.
func publishBuiltinSkills(ctx context.Context, svc *orchestration.Service, logger *slog.Logger) {
	skills, err := clientcli.StoreSkills()
	if err == nil {
		var done []orchestration.BuiltinPublish

		done, err = svc.PublishBuiltinSkills(ctx, skills, orchestration.SkillBuiltin+":"+platform.Version)
		for _, d := range done {
			logger.InfoContext(ctx, "built-in skill published", slog.String("event", "controlplane.builtin_skill"),
				slog.String("skill", d.Name), slog.String("did", d.Did))
		}
	}

	if err != nil {
		logger.ErrorContext(ctx, "publishing the built-in skills failed",
			slog.String("event", "controlplane.builtin_skills_failed"), slog.String("error", err.Error()))
	}
}

// builtinSkills lists the skills this binary ships for the client API (issue #21).
func builtinSkills() ([]clientapi.BuiltinSkill, error) {
	skills, err := clientcli.BuiltinSkills()
	if err != nil {
		return nil, err
	}

	out := make([]clientapi.BuiltinSkill, len(skills))
	for i, s := range skills {
		out[i] = clientapi.BuiltinSkill{Name: s.Name, Description: s.Description}
	}

	return out, nil
}

// channelStore is what the Lark Channels keep: the Channels' own store, and
// the orchestration for the chats, questions and Bots they also use and for
// starting the chat of a Lark chat, which writes both (issue #404).
type channelStore struct {
	*orchestration.Service
	*channelstore.Store
}

// shareViewsWriteEvery is how often the openings of share links counted in memory are written (issue #996), and
// shareViewsLastWrite how long the last write may take as the control plane stops.
const (
	shareViewsWriteEvery = time.Minute
	shareViewsLastWrite  = 15 * time.Second
)

// writeShareViews writes the openings of share links every interval, and once more when ctx ends, so none waits for
// a later opening and the stop loses none, as Coder's stats batcher flushes on its ticker and as it exits
// (coderd/workspacestats/batcher.go).
func writeShareViews(ctx context.Context, svc *orchestration.Service, logger *slog.Logger, every time.Duration) {
	write := func(ctx context.Context) {
		if err := svc.WriteShareViews(ctx); err != nil {
			logger.WarnContext(ctx, "writing the views of share links",
				slog.String("event", "controlplane.share_views_failed"), slog.String("error", err.Error()))
		}
	}

	tick := time.NewTicker(every)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			last, cancel := context.WithTimeout(context.WithoutCancel(ctx), shareViewsLastWrite)
			write(last)
			cancel()

			return
		case <-tick.C:
			write(ctx)
		}
	}
}

// backgroundBeside is the background launcher's command for the coordinator's launcher's: the same command, such as
// sudo -n -u coordinator, with /usr/local/bin/hypomnema-background in place of /usr/local/bin/hypomnema-pi, the two
// launchers setup-coordinator.sh installs side by side and lets the control plane's user run (issue #1084). Nil when
// the coordinator's command is not that launcher, as in tests that play pi.
func backgroundBeside(coordinator []string) []string {
	if len(coordinator) == 0 || filepath.Base(coordinator[len(coordinator)-1]) != "hypomnema-pi" {
		return nil
	}

	out := append([]string{}, coordinator...)
	out[len(out)-1] = filepath.Join(filepath.Dir(coordinator[len(coordinator)-1]), "hypomnema-background")

	return out
}

// appReviews ties a review the owner's GitHub App makes through the service proxy to the Inbox attempt it is made in,
// as its Bot's work (issue #1232, review rounds 2 and 3 of PR #1323). A review it cannot record is only logged: GitHub
// has it, and the Bot is told that inbox_done refuses it.
type appReviews struct {
	svc    *orchestration.Service
	logger *slog.Logger
}

func (a appReviews) AppReviewAttempt(ctx context.Context, chat, bot, repository string, number int) (string, error) {
	return a.svc.AppReviewAttempt(ctx, chat, bot, repository, number)
}

func (a appReviews) AppReviewed(ctx context.Context, r serviceproxy.AppReview) {
	recorded, err := a.svc.RecordAppReview(ctx, r.Chat, r.Bot, r.Attempt, r.Repository, r.Number, r.ID, r.URL)
	if err != nil {
		a.logger.WarnContext(ctx, "a review the GitHub App made could not be recorded",
			slog.String("event", "githubapp.review_failed"), slog.String("repository", r.Repository),
			slog.String("error", err.Error()))

		return
	}

	a.logger.InfoContext(ctx, "the GitHub App made a review", slog.String("event", "githubapp.reviewed"),
		slog.String("repository", r.Repository), slog.Int("number", r.Number), slog.Bool("recorded", recorded))
}
