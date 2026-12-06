// Package clientapi is the control plane's client API (issue #41): one API at
// /api/v1 that the web client, the hypomnema CLI and coordinators call. The
// contract is api/openapi.yaml; the server types are generated into
// clientapi/openapi by oapi-codegen (make openapi-generate).
//
// It follows Omnara's internal/httpapi (0ef1711): a strict server with one
// middleware that authenticates the bearer token and applies the operation's
// policy before the handler runs (openapi_strict.go, openapi_policies.go),
// request validation against the embedded spec (openapi_request_validator.go),
// errors as {code, message} (apierror), and Server-Sent Events with
// Last-Event-ID and a heartbeat (agent_runtime_routes.go).
package clientapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/go-chi/chi/v5/middleware"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/kl3inIT/hypomnema/api"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/machines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/artifactpack"
	"github.com/kl3inIT/hypomnema/internal/shared/skillpack"
)

// BasePath is where the API is served.
const BasePath = "/api/v1"

const (
	// maxBodyBytes bounds a request body.
	maxBodyBytes = 1 << 20
	// heartbeatEvery is the SSE comment interval; Omnara's SDK treats 35 s of
	// silence as a stall.
	heartbeatEvery = 10 * time.Second
	// compressionLevel is gzip's for the contract's JSON answers, Coder's for its site (coderd/coderd.go
	// compressHandler), as webui's.
	compressionLevel = 5
)

// Server serves the client API over the orchestration service.
type Server struct {
	svc    *orchestration.Service
	logger *slog.Logger
	// stop ends long requests (event waits and streams) when the server shuts down.
	stop      <-chan struct{}
	heartbeat time.Duration
	// coordinator reports whether pi works on a chat; nil when none runs.
	coordinator    Coordinator
	runCoordinator string
	// takes are the takes agents filmed of the phone (takes.go); nil: none.
	takes  Takes
	videos Videos
	// machines creates and removes provider machines; nil when the control plane wired none.
	machines Machines
	// githubApp is the owner's GitHub App (issue #1262, githubapp.go); nil when the control plane wired none.
	githubApp           GitHubApp
	githubAppPublicHost string
	// terminals reaches a node for a terminal; nil when the control plane wired none.
	terminals Terminals
	nodeFiles NodeFiles
	botFiles  BotFiles
	// chatFiles removes a deleted chat's files of pi (issue #484); nil when the control plane wired none.
	chatFiles ChatFiles
	// devices reaches the nodes' phones; nil when the control plane wired none.
	devices Devices
	// phone is the phone the owner watches and takes over (issue #417, step 3); nil when the control plane
	// wired none.
	phone      Phone
	phoneViews viewTickets
	tickets    terminalTickets
	// meetingTickets are the tickets to record a meeting's tracks (meetinglive.go).
	meetingTickets meetingTickets
	// trackIdle ends a track that sends no audio for this long; zero: meetingIdle. Tests shorten it.
	trackIdle time.Duration
	// frames are the addresses folder pages' files load from in their locked frames (issue #402), and MCP apps'
	// pages (issue #1772).
	frames artifactFrames
	// mcpApps runs the tools an MCP app's page calls (mcpapps.go); nil: none.
	mcpApps MCPApps
	// browser is the browser every agent shares; nil when the control plane has none.
	browser Browser
	views   viewTickets
	// web searches the web and reads pages (issue #354); nil when the control plane wired none.
	web Web
	// webSearch is the web search chain and its switches (issue #354); nil when the control plane wired none.
	webSearch WebSearchSettings
	// listening is social listening's sources and their switches (issue #1290); nil when none is wired.
	listening ListeningSettings
	// agentCLIs is the fleet's agent CLIs (issue #919); nil when none is wired.
	agentCLIs AgentCLIs
	// coordSync reports the control plane host's coordinator files and pi sync status (issue #1813); nil when unwired.
	coordSync CoordinatorSync
	// alerting is the alerting layer's sources and findings (issue #1757); nil when none is wired.
	alerting Alerting
	// lookAround starts the Bots' looks by hand and tells their next one (issue #1811); nil starts none.
	lookAround LookAround
	// images makes images and imageSettings are the Images page's (issue #431); nil when the control plane wired none.
	images        Images
	imageSettings ImageSettings
	// decisions is the Decisions page's (issue #1751); nil when the control plane wired none.
	decisions Decisions
	// gatewayEgress tests an account's egress node for the Models page (issue #1825); nil when not wired.
	gatewayEgress GatewayEgress
	// muse is the Muse pool (muse.go, issue #782); nil when the control plane has none.
	muse Muse
	// audio hears and makes speech, audioSettings is the Audio page (issue #694); nil when the control plane wired none.
	audio         Audio
	audioSettings AudioSettings
	// botTools are the tools a Bot's pi gets in any chat (issue #723, agentapi.Server.BotTools); nil gives none.
	botTools           func(ctx context.Context, bot orchestration.Bot) []string
	toolUnavailability func(context.Context, string) map[string]string
	// logins counts wrong passwords per address; now is the clock it reads.
	logins *loginLimiter
	// shareGuesses counts unknown link tokens per address (issue #745), as logins counts wrong passwords.
	shareGuesses *loginLimiter
	now          func() time.Time
	// hostTokens keeps git hosts' tokens; nil when the control plane wired none.
	hostTokens HostTokens
	// gitSSHKey is the control plane's SSH key for git (issue #625); nil when the control plane wired none.
	gitSSHKey GitSSHKey
	// pusher sends Web Push notifications (issue #1047); nil when the control plane wired none.
	pusher Pusher
	// secrets is how the owner reaches the vault; nil when the control plane wired none.
	secrets Secrets
	// integrations signs accounts in; nil when the control plane wired none.
	integrations Integrations
	// messaging reads the kept chats of the messaging accounts linked as devices (issue #631).
	messaging Messaging
	// inboxSender sends the owner's replies from the Inbox (issue #1111); nil when the control plane wired none.
	inboxSender InboxSender
	// inboxChats lists the owner's chats with whether the secretary reads each (issue #1270).
	inboxChats InboxChats
	// inboxSends holds one Send at a time for each Inbox item, by its id.
	inboxSends sync.Map
	approvals  Approvals
	// relay sends requests to a Connection that has its own address; nil when the control plane wired none.
	relay        Relay
	larkChannels LarkChannels
	// whatsAppChannels are the WhatsApp Channels' settings (issue #2153).
	whatsAppChannels WhatsAppChannels
	// accounts shows the accounts with the state of their sign-ins and removes one; nil when the control plane
	// wired none, and then an account shows what orchestration knows of it.
	accounts Accounts
	// gatewayKeys manages the gateway's keys; nil when the control plane wired none.
	gatewayKeys GatewayKeys
	// compatibleProviders probes and discovers models for compatible API providers.
	compatibleProviders   CompatibleProviders
	allowPrivateProviders bool
	gatewayUsage          GatewayUsage
	gatewayBreakers       GatewayBreakers
	// tokenAccounts keeps an account from a pasted token; nil when the vault has no key.
	tokenAccounts TokenAccounts
	// gatewayModels lists what the model gateway serves; nil when the control plane wired none.
	gatewayModels GatewayModels
	// accountSignIns are the sign-ins of subscription accounts begun and not completed.
	accountSignIns accountSignIns
	// skillSources fetches a skill from a repository; nil when the control plane wired none.
	skillSources SkillSources
	// skillDirectory searches skills.sh; nil when the control plane wired none.
	skillDirectory SkillDirectory
	// builtinSkills lists the skills the binary ships; nil when the control plane wired none.
	builtinSkills func() ([]BuiltinSkill, error)
	// routines starts the runs of Routines the owner asks for; nil when the control plane wired none.
	routines Routines
	// meetings keeps the meetings and does their work (issue #721); nil when the control plane wired none.
	meetings Meetings
}

// Accounts is what the API asks of the service that signs subscription
// accounts in (issue #199).
type Accounts interface {
	// List returns every account with the state of its sign-in.
	List(ctx context.Context) ([]subscription.Account, error)
	// Remove deletes an account that was signed in here, and its tokens.
	Remove(ctx context.Context, id string) error
	// Limits says how much of an account's windows is used; fresh asks the
	// vendor now.
	Limits(ctx context.Context, id string, fresh bool) (subscription.Limits, error)
	// UseReset uses one of an account's limit resets and returns its limits
	// after it; requestID makes a repeated call the same use.
	UseReset(ctx context.Context, id, requestID, grantID string) (subscription.Limits, error)
	// CheckWorkspace reads the limits of an account of a deactivated workspace once, now, turning nothing on
	// (issue #1414).
	CheckWorkspace(ctx context.Context, id string) (subscription.Limits, error)
	// EndUsageLimit puts an account that rests on a used-up limit back in use when its limits, read again now,
	// show its quota back (issue #1438).
	EndUsageLimit(ctx context.Context, id string) (subscription.Account, error)
	// BeginInBrowser starts a sign-in at the vendor of a runtime whose last
	// address the owner pastes back.
	BeginInBrowser(ctx context.Context, runtime string) (*subscription.Attempt, error)
	// Complete finishes a sign-in and stores it: a new account, or new tokens
	// for the account the vendor's id already has.
	Complete(ctx context.Context, a *subscription.Attempt, pasted, label string) (subscription.Account, error)
	// Import stores the session a vendor's CLI saved in its credentials file
	// (issue #828), as Complete stores a sign-in.
	Import(ctx context.Context, runtime string, raw []byte, label string) (subscription.Account, error)
}

// GatewayModels lists the models the model gateway serves, gives their
// attributes and sets the ones the owner sets (modelgateway.Service).
type GatewayModels interface {
	ListModels(ctx context.Context) ([]modelgateway.Model, error)
	Resolve(ctx context.Context, m modelgateway.Model) (modelgateway.Resolved, error)
	// ResolveAll is Resolve of each model, in their order.
	ResolveAll(ctx context.Context, models []modelgateway.Model) ([]modelgateway.Resolved, error)
	SetAttributes(ctx context.Context, name string, a modelgateway.Attributes) (modelgateway.Model, error)
	// ServedName is the full name a subscription's vendor gives one of its models (Qoder, issue #1750).
	ServedName(ctx context.Context, kind, upstream string) (string, bool)
	// ServedFree reports whether a subscription's vendor gives one of its models free (OpenCode Go, issues #1424, #2107).
	ServedFree(ctx context.Context, kind, upstream string) bool
}

// GatewayKeys manages the keys clients give the gateway
// (modelgateway.Service).
type GatewayKeys interface {
	ListKeys(ctx context.Context) ([]modelgateway.Key, error)
	AddOwnerKey(ctx context.Context, name string, models []string, endpoints []modelgateway.Endpoint,
		routing modelgateway.KeyRouting, policy modelgateway.KeyPolicy) (modelgateway.Key, string, error)
	UpdateKey(ctx context.Context, id string, change modelgateway.KeyUpdate) (modelgateway.Key, error)
	RotateKey(ctx context.Context, id string) (modelgateway.Key, string, error)
	ResetKeyQuota(ctx context.Context, id string) (modelgateway.Key, error)
	KeyValue(ctx context.Context, id string) (string, error)
	RevokeKey(ctx context.Context, id string) error
	// ToolConfig writes the file that points a tool at the gateway with a key (issue #907).
	ToolConfig(ctx context.Context, keyID string, tool modelgateway.Tool, model, baseURL string,
	) (modelgateway.ToolConfig, error)
}

// WithGatewayKeys lets the owner manage the gateway's keys.
func (s *Server) WithGatewayKeys(k GatewayKeys) *Server {
	s.gatewayKeys = k

	return s
}

// TokenAccounts keeps an account from a token the owner pastes; the control
// plane's wiring implements it, as the vault may not be imported here.
type TokenAccounts interface {
	// Add keeps the account and its token and returns the account's id.
	Add(ctx context.Context, runtime, label, token string) (string, error)
}

// WithTokenAccounts lets the owner add an account by pasting its token.
func (s *Server) WithTokenAccounts(t TokenAccounts) *Server {
	s.tokenAccounts = t

	return s
}

// WithAccounts lets the API show the sign-in of an account and remove one.
func (s *Server) WithAccounts(a Accounts) *Server {
	s.accounts = a

	return s
}

// WithGatewayModels lets the API list what the model gateway serves and set
// its models' attributes.
func (s *Server) WithGatewayModels(m GatewayModels) *Server {
	s.gatewayModels = m

	return s
}

// CompatibleProviders tests connectivity and discovers upstream models for compatible API providers.
type CompatibleProviders interface {
	ValidateCompatibleProvider(
		ctx context.Context, req modelgateway.ValidateProviderRequest,
	) modelgateway.ValidateProviderResult
	DiscoverCompatibleModels(ctx context.Context, providerName string) ([]string, error)
}

// WithCompatibleProviders wires compatible-provider validation and model discovery.
func (s *Server) WithCompatibleProviders(c CompatibleProviders) *Server {
	s.compatibleProviders = c

	return s
}

// WithAllowPrivateProviders permits localhost/private/LAN URLs when saving providers (for local/dev or tests).
func (s *Server) WithAllowPrivateProviders(allow bool) *Server {
	s.allowPrivateProviders = allow

	return s
}

// HostTokens is how the API has a Connection's token kept (issue #103). The
// API hands a token over and never gets one back: a secret's value is opened
// only by the control plane's own wiring (issue #66).
type HostTokens interface {
	// Connect keeps a token as a Connection of a git host, replacing the one it had; chats is the owner's choice of
	// "Use in chats" (issue #1412), nil when he made none.
	Connect(ctx context.Context, integration, label, token string, chats *bool) error
	Disconnect(ctx context.Context, integration, label string) error
	// RemoveHost forgets a declared host and its Connections.
	RemoveHost(ctx context.Context, host string) error
}

// WithHostTokens sets where git hosts' tokens are kept.
func (s *Server) WithHostTokens(h HostTokens) *Server {
	s.hostTokens = h

	return s
}

// GitSSHKey is the control plane's one SSH key for git (issue #625): its
// public half, made on the first read. The private half never passes
// through this API.
type GitSSHKey interface {
	PublicKey(ctx context.Context) (string, error)
}

// WithGitSSHKey sets the control plane's SSH key for git.
func (s *Server) WithGitSSHKey(k GitSSHKey) *Server {
	s.gitSSHKey = k

	return s
}

// Coordinator is what the API asks of the coordinator's supervisor.
type Coordinator interface {
	Enabled() bool
	Working(chatID string) bool
	// Watch returns the chat's live frames until stop is called.
	Watch(chatID string) (frames <-chan coordinator.Frame, stop func())
	// Abort asks pi to stop its current turn in the chat.
	Abort(ctx context.Context, chatID string) error
	// Key returns the model gateway's key of the chat's running pi.
	Key(chatID string) (string, bool)
	// Compact asks the chat's pi to compact its context now.
	Compact(ctx context.Context, chatID string) error
	// Stop ends the chat's pi, if one runs, and waits for it to exit: the chat was deleted.
	Stop(chatID string)
}

// WithCoordinator lets chats report whether pi is working on them.
func (s *Server) WithCoordinator(c Coordinator) *Server {
	s.coordinator = c

	return s
}

// WithRunCoordinator names the registered parent token used by the chat supervisor.
func (s *Server) WithRunCoordinator(name string) *Server {
	s.runCoordinator = name

	return s
}

// New returns a Server. Long requests end when stop is closed, so a shutdown
// does not wait for them.
func New(svc *orchestration.Service, logger *slog.Logger, stop <-chan struct{}) *Server {
	return &Server{
		svc: svc, logger: logger, stop: stop, heartbeat: heartbeatEvery, logins: newLoginLimiter(),
		shareGuesses: newLoginLimiter(), now: time.Now,
	}
}

// Machines is what the API asks of the manager of provider machines.
type Machines interface {
	// Create asks a provider for a machine. A node returned with an error is
	// listed as failed, with the reason.
	Create(ctx context.Context, n machines.NewMachine) (orchestration.Node, error)
	// Remove removes any node; a provider's machine is destroyed with it.
	Remove(ctx context.Context, nodeID string) error
	// Stop and Start turn a provider's machine off and on. A node returned
	// with an error is still between the two, and the step is asked again.
	Stop(ctx context.Context, nodeID string) (orchestration.Node, error)
	Start(ctx context.Context, nodeID string) (orchestration.Node, error)
}

// WithMachines sets the manager of provider machines.
func (s *Server) WithMachines(m Machines) *Server {
	s.machines = m

	return s
}

// Register adds the API under BasePath to mux.
func (s *Server) Register(mux *http.ServeMux) error {
	validate, err := requestValidator()
	if err != nil {
		return err
	}

	api := http.NewServeMux()
	openapi.HandlerWithOptions(
		openapi.NewStrictHandlerWithOptions(s, []openapi.StrictMiddlewareFunc{s.authorize},
			openapi.StrictHTTPServerOptions{
				RequestErrorHandlerFunc:  s.writeRequestError,
				ResponseErrorHandlerFunc: s.writeError,
			}),
		openapi.StdHTTPServerOptions{BaseURL: BasePath, BaseRouter: api, ErrorHandlerFunc: s.writeRequestError},
	)

	// A WebSocket is not in the contract's request and response shapes; its ticket is its permission.
	mux.HandleFunc("GET "+BasePath+"/terminals/{ticket}", s.terminalSocket)
	mux.HandleFunc("GET "+BasePath+"/browser/views/{ticket}", s.browserViewSocket)
	mux.HandleFunc("GET "+BasePath+"/device/views/{ticket}", s.phoneViewSocket)
	// A track of a meeting recorded live (issue #820): the ticket names the meeting and the track.
	mux.HandleFunc("GET "+BasePath+"/meetings/{meeting_id}/stream/{ticket}", s.meetingSocket)
	// A folder page's files, for its sandboxed frame, which sends no sign-in: the token in the address is the
	// permission (issue #402).
	mux.HandleFunc(artifactFilesPath+"{token}/{path...}", s.artifactFiles)

	// An MCP app's page, for its sandboxed frame, which sends no sign-in either (issue #1772, mcpapps.go).
	mux.HandleFunc(mcpAppFramesPath+"{token}", s.mcpAppFrame)

	// A view-only link's files (issue #745), checked against the link on every request, as a frame's are.
	mux.HandleFunc(sharesPath+"{token}/files/{rev}/{path...}", s.shareFiles)

	// A track of the videos' music library (issue #910, row 6a): checked before its body is read, which the
	// contract's validator would read whole first.
	mux.HandleFunc("POST "+musicUploadPath, s.uploadMusic)

	// The GitHub App's pages, in the owner's browser (issue #1262).
	s.registerGitHubAppPages(mux)

	// An MCP server's OAuth sign-in: the metadata document and the callback (issue #1772).
	s.registerMCPOAuthPages(mux)

	// The contract's JSON answers go gzipped to a client that accepts it (issue #1129): a long chat's newest page of
	// history, mostly tool results, is five times smaller on the wire (218 KB to 41 KB), which a slow link takes
	// seconds to bring. Kubernetes' API server gzips its JSON answers by default (APIResponseCompression), through the
	// compressor the site uses here (webui, Coder's level). Only JSON: a stream (text/event-stream) and a file keep
	// their bytes as written.
	compress := middleware.NewCompressor(compressionLevel, "application/json")

	contract := compress.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := bodyLimit(r)
		if limit > maxBodyBytes {
			// A file (a recording, a skill's archive, an artifact's files) takes longer to arrive than the server's
			// read timeout, counted from the request's start, and its answer is written after it: both deadlines are
			// moved before the contract's validator reads the body (issue #779).
			uploadDeadline(w)
		}

		r.Body = http.MaxBytesReader(w, r.Body, limit)
		validate(api).ServeHTTP(w, r)
	}))

	mux.Handle(BasePath+"/", contract)
	// What a link shows is read without sign-in, never indexed, cached or framed (shareHeaders).
	mux.Handle(sharesPath, withShareHeaders(contract))

	return nil
}

// maxAttachmentBody bounds a script run's file as its launcher gives it (AttachRoutineFile): the file in base64 and
// the rest of the request.
const maxAttachmentBody = (routinestore.MaxAttachmentBytes+2)/3*4 + 64<<10

// bodyLimit is what a request's body may hold: a skill's archive
// (skillpack.MaxArchive) and an artifact's files (artifactpack.MaxBody) are
// the bodies over the default.
func bodyLimit(r *http.Request) int64 {
	if r.Method == http.MethodPost && r.URL.Path == BasePath+"/skills/archive" {
		return skillpack.MaxArchive
	}

	if r.Method == http.MethodPost && r.URL.Path == BasePath+"/artifacts" {
		return artifactpack.MaxBody
	}

	if r.Method == http.MethodPost && r.URL.Path == BasePath+"/images/generations" {
		return modelgateway.MaxImageRequestBytes
	}

	if r.Method == http.MethodPost && r.URL.Path == BasePath+"/audio/transcriptions" {
		return maxTranscribeBody
	}

	if r.Method == http.MethodPost && r.URL.Path == BasePath+"/meetings" {
		return meetings.MaxRecording
	}

	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, BasePath+"/routines/") &&
		strings.HasSuffix(r.URL.Path, "/attachment") {
		return maxAttachmentBody
	}

	return maxBodyBytes
}

// authenticate returns who makes a request: the user of its session cookie,
// acting as the owner, or else the token it bears.
func (s *Server) authenticate(ctx context.Context, r *http.Request) (orchestration.Token, string, error) {
	if secret := sessionSecret(r); secret != "" {
		u, session, err := s.svc.Users().AuthenticateSession(ctx, secret)
		if err == nil {
			return orchestration.Token{ID: u.ID, Name: u.Name, Kind: bearertoken.Owner}, session.ID, nil
		}

		if !errors.Is(err, orchestration.ErrNotFound) {
			return orchestration.Token{}, "", err
		}
	}

	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || secret == "" {
		return orchestration.Token{}, "", errUnauthorized
	}

	tok, err := s.svc.AuthenticateToken(ctx, secret)
	if errors.Is(err, orchestration.ErrNotFound) {
		return orchestration.Token{}, "", errUnauthorized
	}

	return tok, "", err
}

// loadSpec reads the client API's contract, read from api/openapi.yaml as embedded
// (issue #754).
func loadSpec() (*openapi3.T, error) {
	spec, err := openapi3.NewLoader().LoadFromData(api.Spec)
	if err != nil {
		return nil, fmt.Errorf("reading api/openapi.yaml: %w", err)
	}

	return spec, nil
}

// requestValidator checks every request against the spec before it reaches a
// handler; authentication is the strict middleware's.
func requestValidator() (func(http.Handler) http.Handler, error) {
	spec, err := loadSpec()
	if err != nil {
		return nil, fmt.Errorf("loading the embedded OpenAPI spec: %w", err)
	}

	filter := openapi3filter.Options{
		AuthenticationFunc:  openapi3filter.NoopAuthenticationFunc,
		SkipSettingDefaults: true,
	}
	// A refused request is answered with what is wrong and where, never the
	// value sent: a body may hold a secret, such as the credentials an import
	// sends (issue #828), and the schema error would quote it.
	filter.WithCustomSchemaErrorFunc(schemaErrorMessage)

	return nethttpmiddleware.OapiRequestValidatorWithOptions(spec, &nethttpmiddleware.Options{
		Options:               filter,
		SilenceServersWarning: true,
		ErrorHandlerWithOpts: func(_ context.Context, err error, w http.ResponseWriter, _ *http.Request,
			opts nethttpmiddleware.ErrorHandlerOpts,
		) {
			code := openapi.ValidationFailed

			switch {
			case opts.MatchedRoute == nil && opts.StatusCode == http.StatusNotFound:
				code = openapi.NotFound
			case opts.StatusCode == http.StatusMethodNotAllowed:
				writeJSONError(w, http.StatusMethodNotAllowed, openapi.InvalidRequest, "method not allowed")

				return
			}

			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				code = openapi.RequestTooLarge
			}

			writeJSONError(w, statusOf(code), code, validationMessage(err))
		},
	}), nil
}

// schemaErrorMessage is a schema error's reason and the field it is about,
// without the value or the schema.
func schemaErrorMessage(err *openapi3.SchemaError) string {
	if field := err.JSONPointer(); len(field) > 0 {
		return fmt.Sprintf("%s: %s", strings.Join(field, "."), err.Reason)
	}

	return err.Reason
}

func validationMessage(err error) string {
	var re *openapi3filter.RequestError
	if errors.As(err, &re) {
		return re.Error()
	}

	return err.Error()
}

// principalKey carries the authenticated token in a request's context.
type principalKey struct{}

func principal(ctx context.Context) orchestration.Token {
	t, _ := ctx.Value(principalKey{}).(orchestration.Token)

	return t
}

// authorize authenticates the request, by its session cookie or else its
// bearer token, and applies the operation's policy. Every operation must
// have one (TestEveryOperationHasAPolicy).
func (s *Server) authorize(next openapi.StrictHandlerFunc, operationID string) openapi.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		p, ok := policies[operationID]
		if !ok {
			return nil, fmt.Errorf("operation %s has no policy", operationID)
		}

		c := newCaller(r)

		if p.public {
			ctx = context.WithValue(ctx, callerKey{}, c)

			return next(ctx, w, r.WithContext(ctx), request)
		}

		tok, sessionID, err := s.authenticate(ctx, r)
		if err != nil {
			return nil, err
		}

		c.sessionID = sessionID
		ctx = context.WithValue(context.WithValue(ctx, principalKey{}, tok), callerKey{}, c)
		if tok.Kind == bearertoken.Bot && tok.Chat != "" && operationID != "GetChatGatewayKey" {
			read, err := s.svc.ReadRun(ctx, tok.Chat)
			if err != nil {
				return nil, err
			}
			if read {
				return nil, fmt.Errorf("%w: %s", errForbidden, agenttool.ReadRunRefusal)
			}
		}
		// A read Routine's check script has the rights of its runs, which have none here: it reads through the
		// agent API's tools (owner, 2026-11-21 on #1023). Its run's access decides, as the run started.
		if tok.Kind == bearertoken.Bot && tok.Routine != "" {
			reads, err := s.svc.RoutineScriptReads(ctx, tok.RoutineRun)
			if err != nil {
				return nil, err
			}
			if reads {
				return nil, fmt.Errorf("%w: %s", errForbidden, agenttool.ReadRunRefusal)
			}
		}

		if err := s.checkPolicy(ctx, p, tok, request); err != nil {
			return nil, err
		}

		if p.long {
			// Event waits and streams outlive the server's write timeout.
			_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		}

		return next(ctx, w, r.WithContext(ctx), request)
	}
}

// uploadWithin bounds a file's upload: 128 MB at about 300 kbit/s. Go's server applies one read timeout to a whole
// request, so a route that takes a file moves its own deadlines (http.ResponseController), as the streams lift their
// write deadline. The body's size stays bounded by bodyLimit.
const uploadWithin = time.Hour

// uploadDeadline gives the request's body and its answer uploadWithin from now.
func uploadDeadline(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	at := time.Now().Add(uploadWithin)
	_ = rc.SetReadDeadline(at)
	_ = rc.SetWriteDeadline(at)
}
