package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting/awscost"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browser/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browsertake"
	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	larkchannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/lark"
	wachannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	gatewayegress "github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/inbox"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/lookaround"
	"github.com/kl3inIT/hypomnema/internal/controlplane/machines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/telegram"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/zalo"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/phone"
	"github.com/kl3inIT/hypomnema/internal/controlplane/pullrequests"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretary"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/skillsource"
	"github.com/kl3inIT/hypomnema/internal/controlplane/skillssh"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/takes"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos/ffmpeg"
	"github.com/kl3inIT/hypomnema/internal/controlplane/webpush"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
	"github.com/kl3inIT/hypomnema/internal/controlplane/webui"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/web"
)

// initMessaging wires the integration service, remote MCP event webhook, and
// local messaging device databases (WhatsApp, Zalo, Telegram). The returned
// closeFn releases resources in reverse open order (From: .tmp/gitea/routers/init.go,
// .tmp/omnara/cmd/api/main.go).
func initMessaging(
	ctx context.Context, cfg Config, svc *orchestration.Service, secrets *vault.Service,
	mux *http.ServeMux, logger *slog.Logger,
) (*integration.Service, func(context.Context, string, string) error, func(), error) {
	// Remote MCP servers (issue #1772): the control plane is their client, and no request of it reaches an address
	// inside the network (mcpclient.New, safedial).
	integrations := integration.New(svc, secrets, platform.SystemClock{}, platform.NewID,
		integration.Google(), integration.Lark(), integration.Superset(), integration.AWS(), integration.WhatsApp(),
		integration.Zalo(), integration.Telegram(), integration.MCP()).
		WithMCP(mcpclient.New(platform.Version, nil)).WithMCPOAuth(cfg.PublicURL).WithMCPEvents(svc, logger)
	// The servers' events (issue #1772, decision 20): their deliveries, signed with the secret the control plane gave
	// each server, which is their only credential, as GitHub's above; and the passes that keep them subscribed.
	mux.HandleFunc("POST "+integration.MCPEventsPath+"{label}/{binding}", integrations.ServeMCPEvents)

	// The owner's WhatsApp, linked as a device of his (issue #615): its sessions are whatsmeow's, in a database
	// of their own beside this one, and are opened again as the control plane starts.
	wa, err := whatsapp.Open(ctx, filepath.Join(filepath.Dir(cfg.Database.Path), whatsapp.OwnerSessionsFile), logger)
	if err != nil {
		return nil, nil, nil, err
	}

	integrations.WithDevices(integration.WhatsAppID, wa)

	// The owner's Zalo (issue #657): zca-js in a bridge run with the machine's Node, its session and chats in
	// zalo.db. A control plane that cannot run the bridge links no Zalo account, and says why.
	var zl *zalo.Service
	if z, err := zalo.Open(ctx, filepath.Join(filepath.Dir(cfg.Database.Path), "zalo.db"), cfg.Node, logger); err != nil {
		logger.WarnContext(ctx, "Zalo accounts cannot be linked", slog.String("error", err.Error()))
	} else {
		zl = z

		integrations.WithDevices(integration.ZaloID, zl)
	}

	// The owner's Telegram (issue #1184): gotd's user client in process, its session and chats in telegram.db; it
	// links once his api_id and api_hash are in the vault.
	tgm, err := telegram.Open(ctx, filepath.Join(filepath.Dir(cfg.Database.Path), "telegram.db"), secrets, logger)
	if err != nil {
		if zl != nil {
			_ = zl.Close()
		}

		_ = wa.Close()

		return nil, nil, nil, err
	}

	integrations.WithDevices(integration.TelegramID, tgm.Device())

	if err := integrations.OpenDevices(ctx); err != nil {
		logger.WarnContext(ctx, "a linked account's session could not be opened", slog.String("error", err.Error()))
	}

	// What each account can really do is read at its service and said action by action from the proxy's
	// catalog (issue #567): on connect, on sign-in again, on the owner's check, and after a 403.
	checkAccess := func(ctx context.Context, id, label string) error {
		// A git host's Connection is a token the owner typed in: there is nothing to read at the service.
		if !integrations.Has(id) {
			return nil
		}

		held, err := integrations.Holdings(ctx, id, label)
		if err != nil {
			return err
		}

		return svc.SetConnectionAccess(ctx, id, label, serviceproxy.Assess(held, time.Now()))
	}
	integrations.WithChecker(checkAccess)

	closeFn := func() {
		integrations.CloseMCP()
		integrations.CloseDevices()
		_ = tgm.Close()
		if zl != nil {
			_ = zl.Close()
		}
		_ = wa.Close()
	}

	return integrations, checkAccess, closeFn, nil
}

type gatewayStack struct {
	subscriptions    *subscription.Service
	vendor           *subscription.VendorModels
	gateway          *modelgateway.Service
	workerKeys       dispatchKeys
	limitHistoryDone <-chan struct{}
}

// initGateway wires subscription accounts, vendor model discovery, the model
// gateway service, limit-history recording, and worker dispatch keys.
func initGateway(
	ctx context.Context, cfg Config, pool *sqlite.DB, svc *orchestration.Service,
	secrets *vault.Service, logger *slog.Logger,
) gatewayStack {
	subscriptions := newSubscriptions(cfg, svc, secrets, logger)
	// The subscription providers' models (VendorModels), made here so that adding an account with a key reads its
	// list at once (issue #1752); its loop starts below.
	vendor, servedLimits, servedNames := gatewayVendorModels(subscriptions, svc, logger, "")
	gateway := modelgateway.New(pool.WriteDB(), platform.SystemClock{}, platform.NewID, gatewayProviders(svc),
		gatewaySecrets(secrets)).WithReadDB(pool.ReadDB()).WithKeyVault(secrets).
		WithProviderList(gatewayProviderList(svc)).
		WithServedLimits(servedLimits).WithServedWire(gatewayServedWire(subscriptions)).
		WithServedName(servedNames).
		WithServedFree(gatewayServedFree(subscriptions))
	limitHistoryDone := subscriptions.StartLimitHistory(ctx, gateway.RecordLimitReading)
	subscriptions.LoadLimitHistory(ctx, gatewayLimitReadings(gateway))
	workerKeys := dispatchKeys{gateway: gateway, svc: svc, logger: logger}

	return gatewayStack{
		subscriptions:    subscriptions,
		vendor:           vendor,
		gateway:          gateway,
		workerKeys:       workerKeys,
		limitHistoryDone: limitHistoryDone,
	}
}

type mediaStack struct {
	shared       *browser.Engine
	musePool     *muse.Service
	searchRules  egress.Rules
	webSearch    *websearch.Service
	metered      modelgateway.MeteredWeb
	voice        *speech.Service
	phoneTakes   *takes.Store
	videoSvc     *videos.Service
	sharedPhone  *phone.Phone
	browserTakes *browsertake.Recorder
}

// initMedia wires the shared browser, Muse pool, web search, speech, phone
// device, takes store, ffmpeg installer, videos service, and browser takes.
func initMedia(
	ctx context.Context, cfg Config, pool *sqlite.DB, svc *orchestration.Service,
	secrets *vault.Service, gateway *modelgateway.Service, nodes *nodeapi.Server,
	machineMgr *machines.Manager, agents *agentapi.Server, logger *slog.Logger,
) (mediaStack, func(), error) {
	// The browser every agent shares (issue #193). Nothing is installed or started until an agent uses it. Its
	// directory is made absolute: agent-browser's sockets are named by their full path.
	browserDir, err := filepath.Abs(cfg.BrowserDir)
	if err != nil {
		return mediaStack{}, nil, fmt.Errorf("the browser's directory: %w", err)
	}

	// The browser never reaches the control plane's own port, whatever the owner's list allows (issue #202).
	var ownPorts []uint16

	if _, port, err := net.SplitHostPort(cfg.HTTPAddr); err == nil {
		if n, err := strconv.ParseUint(port, 10, 16); err == nil && n != 0 {
			ownPorts = append(ownPorts, uint16(n))
		}
	}

	shared := browser.New(browser.Config{
		Dir: browserDir, NoSandbox: cfg.BrowserNoSandbox, Allow: cfg.BrowserAllow, OwnPorts: ownPorts,
		Language: cfg.BrowserLanguage, TimeZone: cfg.BrowserTimeZone, Logger: logger,
	})
	if !cfg.BrowserOff {
		agents.WithBrowser(shared)
	}

	// The owner's Muse accounts, a pool any agent asks (issue #782), in the shared browser's Chrome.
	musePool := openMuse(ctx, cfg, svc, secrets, shared, logger)
	closeFn := func() {
		if musePool != nil {
			_ = musePool.Close()
		}
	}

	if musePool != nil {
		agents.WithMuse(musePool)
	}

	// The web's search and pages (issue #354). A page is read only where the shared browser may go: the same
	// rules, the owner's list of private destinations and the control plane's own port.
	searchRules := egress.Rules{Allow: cfg.BrowserAllow, OwnPort: func(port uint16) bool {
		return slices.Contains(ownPorts, port)
	}}
	webSearch := websearch.New(websearch.Config{
		// What the owner set on the Web search page and the keys in the vault, read at each search.
		Keys: searchKeys(secrets, logger), Settings: gateway.SearchSettings, Usage: gateway,
		Logger: logger,
		Rules:  searchRules,
	})
	metered := modelgateway.MeteredWeb{Web: webSearch, Gateway: gateway, Logger: logger}

	// Speech-to-text and text-to-speech (issue #694), with the owner's keys in the vault and what the owner set on
	// the Audio page, read at each call.
	voice := speech.New(speech.Config{
		Keys: speechKeys(secrets, logger), Settings: gateway.AudioSettings, Logger: logger,
	})
	agents.WithRuntimes(dispatchRuntime(svc))

	// The phone a node holds (issue #417), given to every worker as the browser is. A call that finds its
	// machine stopped starts it as `machines start` does.
	// The takes agents film of it (issue #817) are kept in the data folder.
	phoneTakes, err := takes.Open(filepath.Join(filepath.Dir(cfg.Database.Path), "takes"))
	if err != nil {
		closeFn()

		return mediaStack{}, nil, err
	}

	// The ffmpeg videos are made with (issue #818, row 9): a pinned build installed beside the database, in the
	// background so that serving does not wait for it.
	ffmpegOff := errors.New("ffmpeg is off on this control plane (HYPOMNEMA_FFMPEG=0)")
	ffmpegTools := func(context.Context) (ffmpeg.Tools, error) { return ffmpeg.Tools{}, ffmpegOff }
	ffmpegReady := func() (ffmpeg.Tools, error) { return ffmpeg.Tools{}, ffmpegOff }

	if !cfg.FFmpegOff {
		installer := ffmpeg.New(ffmpeg.Config{
			Dir: filepath.Join(filepath.Dir(cfg.Database.Path), "ffmpeg"), Logger: logger,
		})
		installer.Start(ctx)
		ffmpegTools, ffmpegReady = installer.Ensure, installer.Ready
	}

	// The videos made of the takes (issue #818, rows 1, 2, 5 and 6): rows beside the others, files in videos/
	// beside the database, one runner making them one at a time.
	// New sweeps the music folder once, before anything is served; no request's context is there yet.
	videoSvc, err := videos.New(videos.Config{ //nolint:contextcheck // As above.
		DB: pool.WriteDB(), Dir: filepath.Join(filepath.Dir(cfg.Database.Path), "videos"), Takes: phoneTakes,
		Speech:   modelgateway.VideoAudio{Speech: voice, Gateway: gateway, BotOf: chatBot(svc), Logger: logger},
		Settings: gateway.AudioSettings, Tools: ffmpegTools, Ready: ffmpegReady, Logger: logger,
	})
	if err != nil {
		closeFn()

		return mediaStack{}, nil, err
	}

	sharedPhone := phone.New(phone.Config{
		Nodes: svc, Link: nodes, Machines: machineMgr, Views: nodeViews(nodes), Logger: logger,
		Takes: phoneTakes, WorkAlive: workAlive(svc, logger),
	})
	agents.WithDevice(sharedPhone)
	agents.WithVideos(videoSvc, phoneTakes)

	// The takes agents film of their tabs of the shared browser (issue #1189), kept with the phone's and encoded
	// with the videos' ffmpeg.
	browserTakes := browsertake.New(browsertake.Config{
		Browser: browsertake.Engine(shared), Takes: phoneTakes, Tools: ffmpegTools,
		WorkAlive: workAlive(svc, logger), Logger: logger,
	})
	if !cfg.BrowserOff {
		agents.WithBrowserTakes(browserTakes)
	}

	// An agent's commands on a node's machine (issue #543), sudo given the node's password from the vault.
	// A command on the phone's node starts its machine stopped for idleness, as a phone call does (issue #1083).
	agents.WithNodeExec(svc, nodes, nodeSudo(secrets)).WithNodeUse(sharedPhone)
	nodes.WithPhone(sharedPhone.Held)
	nodes.WithTakes(phoneTakes, sharedPhone.NodeTakes)

	return mediaStack{
		shared:       shared,
		musePool:     musePool,
		searchRules:  searchRules,
		webSearch:    webSearch,
		metered:      metered,
		voice:        voice,
		phoneTakes:   phoneTakes,
		videoSvc:     videoSvc,
		sharedPhone:  sharedPhone,
		browserTakes: browserTakes,
	}, closeFn, nil
}

type proxyInboxStack struct {
	proxy          *serviceproxy.Proxy
	ownerReplies   inbox.Sender
	secretaryChats inbox.Chats
	larkToken      func(context.Context, string) (string, error)
}

// initServiceProxyAndInbox wires the service proxy and the Inbox sent-checker,
// reply sender, and secretary chat list.
func initServiceProxyAndInbox(
	svc *orchestration.Service, integrations *integration.Service, tokens connections,
	app *githubapp.App, agents *agentapi.Server,
	checkAccess func(context.Context, string, string) error,
	mux *http.ServeMux, logger *slog.Logger,
) (proxyInboxStack, error) {
	// The service proxy: an agent's tool reaches a connected service through it and never holds the token.
	proxy, err := serviceproxy.New(serviceproxy.Config{
		Agents: agents, Store: svc, Logger: logger,
		Token: func(ctx context.Context, id, label string) (string, error) {
			// A git host's Connection (github.com, issue #685) keeps its token with the git hosts.
			if !integrations.Has(id) {
				return tokens.Of(ctx, id, label)
			}

			token, err := integrations.Token(ctx, id, label)

			return token.AccessToken, err
		},
		// A Bot's gh on a repository the owner's GitHub App is installed on goes with the App's token (issue #1262).
		RepoToken: func(ctx context.Context, id, repo string) (string, bool) {
			token, ok, err := app.TokenFor(ctx, id, repo)

			return token.Value, err == nil && ok
		},
		// A Bot limited to some repositories reads GitHub with a token of the App limited to them (issue #2237).
		ReposToken: botReposToken(app),
		// A review the App makes through it is its Bot's attempt's work (issue #1232).
		AppReviews: appReviews{svc: svc, logger: logger},
		// A request to AWS is signed again with the session of the role it was made for (issue #331).
		AWS: integrations.RoleCredentials,
		// A Connection that has its own address (Superset) is sent a relayed request by the service that signs
		// it in, which adds the token there.
		Send: func(ctx context.Context, id, label string, r serviceproxy.Sent) (serviceproxy.Answer, error) {
			answer, err := integrations.Call(ctx, id, label, integration.AccountRequest{
				Method: r.Method, Path: r.Path, RawQuery: r.RawQuery, ContentType: r.ContentType, Body: r.Body,
			})

			return serviceproxy.Answer{
				Status: answer.Status, ContentType: answer.ContentType, Body: answer.Body,
			}, err
		},
		Recheck: checkAccess,
	})
	if err != nil {
		return proxyInboxStack{}, err
	}

	proxy.Register(mux)
	// Superset's tools of a worker and a Bot's pi (issue #536) are relayed through the same decision as the
	// client API's Superset routes; the proxy is made after the agent API it asks who an agent is.
	agents.WithRelay(proxy)
	agents.WithMessaging(integrations).WithJudge(proxy).WithRemoteMCP(integrations)

	// The owner's own Lark sign-in, by its label.
	larkToken := func(ctx context.Context, label string) (string, error) {
		if !integrations.Has(larkIntegration) {
			return tokens.Of(ctx, larkIntegration, label)
		}

		token, err := integrations.Token(ctx, larkIntegration, label)

		return token.AccessToken, err
	}

	// The Inbox checks the message the owner sent that a Bot gives as evidence that he answered (issue #1004).
	svc.Inbox().WithSent(inbox.NewSent(inbox.Config{
		Messages: integrations.Messages, Members: integrations.Members, LarkToken: larkToken,
		LarkURL: "https://" + serviceproxy.LarkHost, Client: &http.Client{Timeout: 30 * time.Second},
	}))
	// The owner sends a reply from the Inbox through his own accounts (issue #1111), tagging whom it names (#1200).
	ownerReplies := inbox.NewSender(inbox.Config{
		Send: integrations.Send, Messages: integrations.Messages, Members: integrations.Members, LarkToken: larkToken,
		GoogleToken: func(ctx context.Context, label string) (string, error) {
			token, err := integrations.Token(ctx, integration.GoogleID, label)

			return token.AccessToken, err
		},
		LarkURL: "https://" + serviceproxy.LarkHost, GmailURL: "https://gmail.googleapis.com",
		Client: &http.Client{Timeout: 30 * time.Second}, Log: logger,
	})
	// The owner's chats with whether the secretary reads each (issue #1270).
	secretaryChats := inbox.NewChats(inbox.Config{
		Chats: integrations.Chats, KeptChat: integrations.KeptChat, ChatReads: svc.Inbox().ChatReads,
		LarkToken: larkToken, LarkURL: "https://" + serviceproxy.LarkHost,
		Client: &http.Client{Timeout: 30 * time.Second},
	})

	return proxyInboxStack{
		proxy:          proxy,
		ownerReplies:   ownerReplies,
		secretaryChats: secretaryChats,
		larkToken:      larkToken,
	}, nil
}

// initListening wires social listening sources (keyless, Muse, signed-in,
// Chinese sites, and pinned yt-dlp) and returns the listening service.
func initListening(
	ctx context.Context, cfg Config, pool *sqlite.DB, secrets *vault.Service,
	media mediaStack, tellListening *func(context.Context, listening.Broken), logger *slog.Logger,
) *listening.Service {
	// Facebook, Instagram and Threads through the Muse pool (issue #1292), then X, LinkedIn and TikTok as the owner's
	// signed-in accounts (issues #1291 and #1294), and Zhihu, Weibo, Douyin and Xiaohongshu the same way (issue #1362),
	// their cookies in the vault, LinkedIn, TikTok and the Chinese sites read in the shared browser. YouTube and
	// TikTok's fallback run the control plane's own pinned yt-dlp and Deno, installed beside the database in the
	// background as ffmpeg is, never one a server happens to have on its PATH (issue #1374).
	ytDlp := listeningYtDlp(ctx, cfg, logger)
	listenPlatforms := listening.Sources(
		listening.Endpoints{Pages: websearch.PageClient(media.searchRules), YtDlp: ytDlp}, http.DefaultClient)
	listenPlatforms = append(listenPlatforms,
		listening.MuseSources(listeningMuse(media.musePool), http.DefaultClient)...)
	listenPlatforms = append(listenPlatforms,
		listening.SignedSources(listening.Endpoints{YtDlp: ytDlp}, http.DefaultClient)...)
	listenPlatforms = append(listenPlatforms,
		listening.SignedChineseSources(listening.Endpoints{}, http.DefaultClient)...)
	listenBrowser, listenSecrets := listeningAccounts(cfg, secrets, media.shared)

	return listening.New(listening.Config{
		Platforms: listenPlatforms,
		Logger:    logger, DB: pool.WriteDB(),
		ReviewModel: cfg.ListeningReviewModel, ReadModel: cfg.ListeningReadModel,
		Browser: listenBrowser, Secrets: listenSecrets, SecretName: listeningSecretName,
		Tell: func(ctx context.Context, b listening.Broken) {
			if *tellListening != nil {
				(*tellListening)(ctx, b)
			}
		},
	})
}

// initAlerting registers alerting sources (AWS Cost Explorer) and constructs
// the alerting service wired to the main Bot's Lark Channels.
func initAlerting(
	svc *orchestration.Service, integrations *integration.Service,
	runtime *channels.Channels, logger *slog.Logger,
) (*alerting.Alerting, error) {
	// The alerting layer (issue #1757): the sources switched on in its store are read on their intervals, and what
	// fires, escalates and resolves is told to the owner as a card through the main Bot's Lark Channels. The AWS cost
	// source reads Cost Explorer once a day through the AWS Connection the owner names for it; off, or without a
	// Connection, it reads and pays nothing. A new or escalated finding of a source the owner named a Bot for also
	// wakes that Bot in its main chat to explain it, at most once an hour a source (alerting.WakeEvery). The owner
	// switches a source on, names its Connection and Bot, and lists its findings through the client API
	// (`hypomnema alerting`); the Connection and the Bot are checked against the database (alertingDirectory).
	alertSources := alerting.NewRegistry()
	if err := awscost.Register(alertSources, awscost.New(awscost.Config{
		Store: svc.Alerting(), Accounts: awsCostAccounts{svc: svc, roles: awsRoles(integrations)},
	})); err != nil {
		return nil, fmt.Errorf("registering the alerting sources: %w", err)
	}

	return alerting.New(alerting.Config{
		Store: svc.Alerting(), Registry: alertSources, Bots: svc, Directory: alertingDirectory{svc: svc},
		Logger:       logger,
		Destinations: []alerting.Destination{alerting.NewOwnerCard(runtime, orchestration.DefaultBotID, nil)},
	}), nil
}

// initRoutines wires the secretary's built-in Inbox triage pre-run check,
// syncs the embedded secretary Routines, and constructs the Routine runner.
func initRoutines(
	ctx context.Context, cfg Config, svc *orchestration.Service, integrations *integration.Service,
	gatewayServer *modelgateway.Server, proxy *serviceproxy.Proxy, sup *coordinator.Supervisor,
	runtime *channels.Channels, bots clientapi.BotFiles, larkToken func(context.Context, string) (string, error),
	logger *slog.Logger,
) *routines.Runner {
	// Built-in Go pre-run check for the secretary's Inbox triage Routine (issue #1814).
	triageCheck := inbox.NewTriageCheck(inbox.TriageCheckConfig{
		Sources: func(ctx context.Context, botID string) ([]inbox.TriageSource, error) {
			bot, err := svc.GetBot(ctx, botID)
			if err != nil {
				return nil, err
			}

			var out []inbox.TriageSource
			for _, name := range []string{"zalo", "whatsapp", "telegram", "lark", "google"} {
				conns, err := svc.ConnectionsOf(ctx, name)
				if err != nil {
					return nil, err
				}

				for _, c := range conns {
					if !bot.MayUse(c) {
						continue
					}

					switch c.Integration {
					case "zalo", "whatsapp", "telegram":
						out = append(out, inbox.TriageSource{Kind: "messaging", Service: c.Integration, Label: c.Label})
					case "lark":
						if c.User() {
							out = append(out, inbox.TriageSource{
								Kind: "lark", Account: orchestration.Use(c.Integration, c.Label), Label: c.Label,
							})
						}
					case "google":
						out = append(out, inbox.TriageSource{
							Kind: "gmail", Account: orchestration.Use(c.Integration, c.Label), Label: c.Label,
						})
					}
				}
			}

			out = append(out, inbox.TriageSource{Kind: "meetings"})

			return out, nil
		},
		Settings: svc.Inbox().TriageSettings, State: svc.Inbox().TriageState, SaveState: svc.Inbox().SaveTriageState,
		ChatReads: svc.Inbox().ChatReads, Messages: integrations.Messages, Chats: integrations.Chats,
		LarkToken: larkToken,
		GoogleToken: func(ctx context.Context, label string) (string, error) {
			token, err := integrations.Token(ctx, integration.GoogleID, label)

			return token.AccessToken, err
		},
		Meetings: func(ctx context.Context, since time.Time, limit int) ([]meetingstore.Meeting, error) {
			all, err := svc.Meetings().List(ctx, "", 500)
			if err != nil {
				return nil, err
			}

			out := make([]meetingstore.Meeting, 0, min(len(all), limit))
			for _, m := range all {
				if len(out) >= limit {
					break
				}

				changed := m.UpdatedAt
				if m.Notes.WrittenAt != nil && m.Notes.WrittenAt.After(changed) {
					changed = *m.Notes.WrittenAt
				}

				if !since.IsZero() && changed.Before(since) {
					continue
				}

				out = append(out, m)
			}

			return out, nil
		},
		LarkURL: "https://" + serviceproxy.LarkHost, GmailURL: "https://gmail.googleapis.com",
		Decide: func(ctx context.Context, body []byte) ([]byte, error) {
			ans, err := gatewayServer.Decide(ctx, body)
			if err != nil {
				return nil, err
			}

			if ans.Status >= http.StatusBadRequest {
				return nil, fmt.Errorf("decision gateway HTTP %d", ans.Status)
			}

			return ans.Body, nil
		},
		Client: &http.Client{Timeout: 30 * time.Second},
	})

	// Ship and reconcile the embedded secretary Routines (triage and brief) before the Routine runner ticks
	// (issue #1814). Errors are logged without blocking startup, matching publishBuiltinSkills.
	if _, err := secretary.Sync(ctx, svc, bots, logger); err != nil {
		logger.ErrorContext(ctx, "syncing builtin secretary routines failed",
			slog.String("event", "controlplane.secretary_sync_failed"), slog.String("error", err.Error()))
	}

	// The Routines of the Bots (issue #211): the tick, and the runs it starts.
	// A script Routine's output goes to the WhatsApp chat the owner set for it, judged by the service proxy as
	// whatsapp_send is (issue #1890).
	return routines.New(svc, svc.Routines(), routines.Config{
		Command: cfg.RoutineCommand, Coordinator: sup, Owner: runtime, Logger: logger,
		Tokens:  botTokens{svc: svc, coordinator: cfg.CoordinatorToken},
		Deliver: routines.Messaging{Judge: proxy, Send: integrations.Send, Bots: svc},
		PreChecks: map[string]routines.PreCheck{
			routinestore.BuiltinCheckInboxTriage: triageCheck,
		},
	})
}

type clientAPIDeps struct {
	cfg           Config
	svc           *orchestration.Service
	secrets       *vault.Service
	referrers     vault.Referrers
	sup           *coordinator.Supervisor
	gw            gatewayStack
	gatewayServer *modelgateway.Server
	tokens        connections
	sshKey        *gitSSHKey
	app           *githubapp.App
	machineMgr    *machines.Manager
	nodes         *nodeapi.Server
	bots          clientapi.BotFiles
	integrations  *integration.Service
	proxyInbox    proxyInboxStack
	agents        *agentapi.Server
	larkSettings  *larkchannel.Service
	// whatsAppSettings are the WhatsApp Channels' (issue #2153).
	whatsAppSettings *wachannel.Service
	routineRunner    *routines.Runner
	looks            *lookaround.Runner
	meetingWork      *meetings.Service
	media            mediaStack
	listen           *listening.Service
	clis             *agentclis.Service
	coordSync        *coordinatorSyncBridge
	alerts           *alerting.Alerting
	egressResolver   *gatewayegress.Resolver
	pusher           *webpush.Sender
	logger           *slog.Logger
}

// registerClientAPI assembles the client API server, registers its routes and
// the embedded web UI on mux (From: .tmp/omnara/cmd/api/main.go apiOptions).
func registerClientAPI(ctx context.Context, mux *http.ServeMux, d clientAPIDeps) error {
	api := clientapi.New(d.svc, d.logger, ctx.Done()).WithCoordinator(d.sup).
		WithRunCoordinator(d.cfg.CoordinatorToken).
		WithAccounts(d.gw.subscriptions).WithGatewayModels(d.gw.gateway).WithGatewayKeys(d.gw.gateway).
		WithGatewayUsage(d.gw.gateway).
		WithGatewayBreakers(d.gatewayServer).
		WithCompatibleProviders(d.gw.gateway).
		WithHostTokens(d.tokens).WithGitSSHKey(d.sshKey).WithGitHubApp(clientGitHubApp{d.app}, d.cfg.PublicURL).
		WithMachines(d.machineMgr).WithTerminals(nodeTerminals(d.nodes)).WithDevices(d.nodes).
		WithWorkspaces(d.nodes.Files, d.bots).WithChatFiles(newChatFiles(d.cfg.ChatRmCommand)).
		WithSecrets(ownerSecrets{vault: d.secrets, referrers: d.referrers}).
		WithIntegrations(d.integrations).WithMessaging(d.integrations).
		WithInboxSender(d.proxyInbox.ownerReplies).WithMCPApps(d.agents).
		WithInboxChats(d.proxyInbox.secretaryChats).
		WithApprovals(d.proxyInbox.proxy).WithRelay(d.proxyInbox.proxy).WithLarkChannels(d.larkSettings).
		WithWhatsAppChannels(d.whatsAppSettings).
		WithSkillSources(skillsource.NewGitHub(&http.Client{Timeout: 2 * time.Minute})).
		WithSkillDirectory(skillssh.New(&http.Client{Timeout: 30 * time.Second})).
		WithBuiltinSkills(builtinSkills).
		WithRoutines(d.routineRunner).
		WithLookAround(d.looks).
		WithMeetings(d.meetingWork).
		WithWeb(modelgateway.BotWeb{MeteredWeb: d.media.metered, Chats: d.sup}).
		WithWebSearch(webSearchSettings{web: d.media.webSearch, gateway: d.gw.gateway}).
		WithListening(listeningSettings{svc: d.listen, web: d.media.webSearch}).WithAgentCLIs(d.clis).
		WithCoordinatorSync(d.coordSync).WithAlerting(d.alerts).
		WithImages(
			modelgateway.BotImages{Server: d.gatewayServer, Gateway: d.gw.gateway, Chats: d.sup, Logger: d.logger},
			imageSettings{Service: d.gw.gateway, server: d.gatewayServer}).
		WithDecisions(decisionSettings{Service: d.gw.gateway, server: d.gatewayServer}).
		WithGatewayEgress(d.egressResolver).
		WithAudio(
			modelgateway.BotAudio{Speech: d.media.voice, Gateway: d.gw.gateway, Chats: d.sup, Logger: d.logger},
			audioSettings{Service: d.gw.gateway, speech: d.media.voice}).
		WithBotTools(d.agents.BotTools).WithToolUnavailability(d.agents.ToolUnavailability)
	if d.cfg.VaultKeys != nil {
		api.WithTokenAccounts(accountTokens{
			svc: d.svc, vault: d.secrets, keys: keyReader{subs: d.gw.subscriptions, models: d.gw.vendor},
			logger: d.logger,
		})
		api.WithPusher(d.pusher)
	}

	if !d.cfg.BrowserOff {
		api.WithBrowser(ownersBrowser{d.media.shared})
	}

	api.WithPhone(ownersPhone{d.media.sharedPhone})
	api.WithTakes(ownerTakes{
		Store: d.media.phoneTakes, phone: d.media.sharedPhone,
		browser: d.media.browserTakes, videos: d.media.videoSvc,
	})
	api.WithVideos(d.media.videoSvc)

	if d.media.musePool != nil {
		api.WithMuse(d.media.musePool)
	}

	if err := api.Register(mux); err != nil {
		return err
	}

	if assets := web.Dist(); webui.Available(assets) {
		mux.Handle("/", webui.Handler(assets))
	}

	return nil
}

type backgroundLoopDeps struct {
	cfg           Config
	svc           *orchestration.Service
	tokens        connections
	integrations  *integration.Service
	gw            gatewayStack
	machineMgr    *machines.Manager
	prFollower    *pullrequests.Follower
	sup           *coordinator.Supervisor
	listen        *listening.Service
	alerts        *alerting.Alerting
	routineRunner *routines.Runner
	looks         *lookaround.Runner
	runtime       *channels.Channels
	meetingWork   *meetings.Service
	media         mediaStack
	pusher        *webpush.Sender
	app           *githubapp.App
	agents        *agentapi.Server
	coordSync     *coordinatorSyncBridge
	logger        *slog.Logger
}

// startBackgroundLoops registers every control plane background loop on bg so
// shutdown cancels their shared context and waits for all of them to exit
// cleanly. It returns stopShareViews, which the caller invokes after the HTTP
// server has drained its last request.
func startBackgroundLoops(
	ctx context.Context, bg *lifecycleRunner, d backgroundLoopDeps,
) context.CancelFunc {
	bg.Go(ctx, "git_identities", d.tokens.readIdentities)
	bg.Go(ctx, "mcp_events", d.integrations.RunMCPEvents)

	if !d.cfg.BrowserOff {
		bg.Go(ctx, "browser_takes", d.media.browserTakes.Run)
	}

	// The owner's hold on the phone ends as the browser's does (issue #417, step 3).
	bg.Go(ctx, "phone", d.media.sharedPhone.Run)

	// The profiler, when one is asked for, has its own listener and never the server's (issue #586). Like
	// Coder's, a profiler that cannot listen is logged and the control plane serves without it.
	if d.cfg.PprofAddr != "" {
		bg.Go(ctx, "pprof", func(c context.Context) {
			pln, err := (&net.ListenConfig{}).Listen(c, "tcp", d.cfg.PprofAddr)
			if err != nil {
				d.logger.ErrorContext(c, "profiler cannot listen", slog.String("event", "controlplane.pprof.failed"),
					slog.String("addr", d.cfg.PprofAddr), slog.String("error", err.Error()))

				return
			}

			serveProfiler(c, pln, d.logger)
		})
	}

	// The scheduler runs while the server does; if it fails, the server stops.
	bg.GoFatal(ctx, "scheduler", d.svc.Loop)
	bg.Go(ctx, "videos", d.media.videoSvc.Run)
	bg.Go(ctx, "machines", d.machineMgr.Loop)
	// A Dispatch's gateway key stops working when the Dispatch settles.
	bg.Go(ctx, "worker_keys", d.gw.workerKeys.Loop)
	// Tokens of the accounts logged in here are replaced before they end.
	bg.Go(ctx, "subscriptions", d.gw.subscriptions.Loop)

	// The subscription providers are given the models their vendors serve (issue #623), and again as soon as an
	// account's first list of models is read (issue #814); OpenCode Free its free models, with no account (issue
	// #1706).
	d.gw.subscriptions.OnFirstList(func(string) { d.gw.vendor.Update(ctx) })
	bg.Go(ctx, "vendor_models", d.gw.vendor.Loop)

	// Old requests, unused revoked keys and old limit readings are deleted once a day.
	bg.Go(ctx, "gateway_purge", func(c context.Context) {
		d.gw.gateway.PurgeLoop(c, d.logger)
	})

	// The openings of share links are written together once a minute, and a last time once the server has stopped
	// and answered its last request (issue #996).
	shareViewsCtx, stopShareViews := context.WithCancel(context.WithoutCancel(ctx))
	bg.Go(shareViewsCtx, "share_views", func(c context.Context) {
		writeShareViews(c, d.svc, d.logger, shareViewsWriteEvery)
	})

	// The pull requests that succeeded Tasks left with auto-merge on are followed until they merge (issue #1053).
	bg.Go(ctx, "pull_requests", func(c context.Context) {
		d.prFollower.Follow(c, orchestration.LookUpEvery, pullrequests.FollowEvery)
	})
	bg.Go(ctx, "coordinator", func(c context.Context) { _ = d.sup.Run(c) })
	// A social listening source not read for a day is tested, every hour (issue #1290).
	bg.Go(ctx, "listening", func(c context.Context) {
		d.listen.Run(c, listeningSettings{svc: d.listen, web: d.media.webSearch}.search)
	})
	bg.Go(ctx, "alerting", d.alerts.Run)
	bg.Go(ctx, "routines", func(c context.Context) { _ = d.routineRunner.Run(c) })
	bg.Go(ctx, "lookaround", func(c context.Context) { _ = d.looks.Run(c) })
	bg.Go(ctx, "channels", func(c context.Context) { _ = d.runtime.Run(c) })
	// The meetings' recordings are heard and their notes written; a step the last stop interrupted is taken up again.
	bg.Go(ctx, "meetings", d.meetingWork.Run)
	// Idle tabs and the idle Chrome are closed while the server runs, and Chrome when it stops.
	bg.Go(ctx, "browser", d.media.shared.Run)
	// What waits on the owner is pushed to his devices once its transaction commits (issue #1047).
	bg.Go(ctx, "webpush", d.pusher.Run)
	// The GitHub App's calls are answered on GitHub once their Inbox item closes (issue #1232).
	bg.Go(ctx, "githubapp", d.app.Run)

	// `hypomnema update` waits for Bots' turns, tool calls and video renders (issues #716, #1060, #1328).
	// If the socket cannot listen, log the error and serve without it.
	bg.Go(ctx, "control_socket", func(c context.Context) {
		path := controlSocket(d.cfg.Database.Path)
		controlListener, err := listenControl(c, path)
		if err != nil {
			d.logger.ErrorContext(c, "control socket cannot listen",
				slog.String("event", "controlplane.control.failed"),
				slog.String("path", path), slog.String("error", err.Error()))

			return
		}

		serveControl(c, controlListener, d.sup.WorkingChats, d.agents.ToolCalls, d.media.videoSvc.Renders,
			d.sup.BeginUpdate, d.coordSync, d.logger)
	})

	return stopShareViews
}

// botReposToken gives a Bot limited to some github.com repositories a token of the owner's GitHub App limited to
// them (issue #2237), or why there is none.
func botReposToken(app *githubapp.App) serviceproxy.ReposToken {
	return func(ctx context.Context, id string, repos []string) (string, error) {
		if id != serviceproxy.GitHubID {
			return "", fmt.Errorf("%w: only a github.com connection is limited to repositories", orchestration.ErrInvalid)
		}

		token, err := app.TokenOfRepos(ctx, repos)

		return token.Value, err
	}
}
