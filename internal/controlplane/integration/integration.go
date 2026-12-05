package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/connproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Errors. They wrap orchestration's, so both APIs answer them as they answer
// that package's.
var (
	ErrInvalid  = orchestration.ErrInvalid
	ErrNotFound = orchestration.ErrNotFound
	// ErrSignInRequired: the provider refused the Connection's refresh token
	// for good; the owner signs in again.
	ErrSignInRequired = fmt.Errorf("%w: the account must sign in again", orchestration.ErrConflict)
	// ErrSignInFailed: a sign-in did not complete; nothing was stored.
	ErrSignInFailed = fmt.Errorf("%w: the sign-in did not complete", orchestration.ErrInvalid)
)

const (
	// redirect is where the browser is sent after consent. Nothing listens
	// there: the owner copies the address the browser ends on, as Hermes'
	// google-workspace skill has it ("Google deprecated OOB, so we use a
	// localhost redirect", scripts/setup.py) and as this repository's
	// subscription logins do.
	redirect = "http://localhost:1"
	// signInTimeout is how long a started sign-in can be completed, as the
	// subscription logins.
	signInTimeout = 30 * time.Minute
	// refreshLead: a token asked for with less than this left is refreshed
	// first. Onyx refreshes lazily the same way, without a scheduled job.
	refreshLead = 2 * time.Minute
	httpTimeout = 30 * time.Second
	// maxAnswerBytes bounds a provider's answer.
	maxAnswerBytes = 1 << 20
	// maxClientBytes bounds a client's id or secret.
	maxClientBytes = 1024
)

// Store is what the service needs of the store of Connections
// (orchestration.Service).
type Store interface {
	SaveServiceConnection(ctx context.Context, c orchestration.Connection, chats *bool) (orchestration.Connection,
		error)
	ConnectionOf(ctx context.Context, integration, label string) (orchestration.Connection, error)
	ConnectionsOf(ctx context.Context, integration string) ([]orchestration.Connection, error)
	RemoveConnection(ctx context.Context, integration, label string) (orchestration.Connection, error)
	SetConnectionChats(ctx context.Context, integration, label string, allowed bool) (orchestration.Connection, error)
	SetConnectionWorkers(ctx context.Context, integration, label string, on bool) (orchestration.Connection, error)
	SetConnectionProxy(ctx context.Context, integration, label, proxy string) (orchestration.Connection, error)
	SetConnectionDialAddress(ctx context.Context, integration, label, dial string) (orchestration.Connection, error)
	SetIntegrationClient(ctx context.Context, integration, clientID, secret string) error
	IntegrationClientOf(ctx context.Context, integration string) (orchestration.IntegrationClient, error)
	SetConnectionSignInFailed(ctx context.Context, integration, label string, failed bool) error
	SetConnectionTimeouts(ctx context.Context, integration, label string, connect, call *time.Duration,
	) (orchestration.Connection, error)
	SetConnectionToolFilter(ctx context.Context, integration, label string, include, exclude *[]string,
	) (orchestration.Connection, error)
}

// Service signs in and refreshes the Connections of the Integrations it was
// given.
type Service struct {
	store  Store
	vault  *vault.Service
	defs   []Definition
	client *http.Client
	clock  platform.Clock
	newID  func(prefix string) string

	mu      sync.Mutex
	signIns map[string]*signIn
	// appTokens is the token in use of each Connection that is an app, by
	// "integration:label".
	appTokens map[string]Token
	// accounts is what each Connection of kind account is signed in with, by
	// "integration:label"; accountWays are the transports its requests are sent with, by its proxy (issue #850).
	accounts    map[string]accountSession
	accountWays *connproxy.Transports
	// roles is the session of each Connection that is a role, by
	// "integration:label" (aws.go); stsEndpoint replaces STS's own address,
	// for a test.
	roles       map[string]awsRole
	stsEndpoint string
	// after is time.After outside tests: the pause between two polls of a device sign-in (larkuser.go).
	after func(time.Duration) <-chan time.Time
	// checker reads and keeps what a Connection's account can do (holdings.go); nil when none was wired.
	checker Checker
	// devices is the messaging service of each Integration of kind device, by its id, and held the session of
	// each of its Connections, by "integration:label" (device.go).
	devices map[string]messaging.Service
	held    map[string]messaging.Account
	// deviceMu orders the changes of a device Connection: a link saved, a disconnect.
	deviceMu sync.Mutex
	// mcp speaks to the remote MCP servers, and mcpStatus is what was last read of each, by "integration:label"
	// (mcp.go); mcp is nil when none was wired.
	mcp *mcpclient.Client
	// mcpMu guards mcpStatus and mcpGen, the generation of the check of each server that may still keep its result;
	// mcpSeq numbers the checks. mcpWriteMu orders the changes of a server: an add, a change, a removal.
	mcpMu      sync.Mutex
	mcpStatus  map[string]MCPStatus
	mcpGen     map[string]uint64
	mcpSeq     uint64
	mcpWriteMu sync.Mutex
	// mcpLive is the session and the tools of each server agents use, by label (mcptools.go), guarded by mcpLiveMu.
	mcpLiveMu sync.Mutex
	mcpLive   map[string]*mcpLive
	// mcpPublic is the control plane's public URL, which MCP sign-ins come back to (mcpoauth.go); mcpRefreshed is
	// the version of each issuer's tokens a refresh after a 401 gave, guarded by mcpMu.
	mcpPublic    string
	mcpRefreshed map[string]int
	// mcpRegisterMu makes one client registration at a time (mcpoauth.go, registeredClient), so two sign-ins that
	// start together at an authorization server register one client there.
	mcpRegisterMu sync.Mutex
	// events subscribes the servers' events and receives them (mcpevents.go); nil when none was wired.
	events *mcpEvents
}

// signIn is one sign-in the owner started and has not completed.
type signIn struct {
	def      Definition
	label    string
	asked    []Grant
	state    string
	verifier string
	started  time.Time
	// chats is the owner's choice of "Use in chats" made as he started it (issue #1412), kept with the sign-in
	// until it ends, so that two sign-ins of one label each keep their own; nil when he made none.
	chats *bool
	// device is set for a person's sign-in through an app, by device code (larkuser.go); the fields above
	// that are not the definition, the label and the start are then unused.
	device *deviceSignIn
	// link is set for the linking of a messaging account (device.go); the same fields are then unused.
	link *deviceLink
	// mcp is set for a sign-in to a remote MCP server (mcpoauth.go); the same fields are then unused.
	mcp *mcpSignIn
}

// New returns a Service for the given Integrations.
func New(store Store, secrets *vault.Service, clock platform.Clock, newID func(string) string, defs ...Definition,
) *Service {
	return &Service{
		store: store, vault: secrets, defs: defs, client: &http.Client{Timeout: httpTimeout}, clock: clock,
		newID: newID, signIns: map[string]*signIn{}, appTokens: map[string]Token{},
		accounts: map[string]accountSession{}, accountWays: newAccountWays(), roles: map[string]awsRole{},
		after: time.After, devices: map[string]messaging.Service{}, held: map[string]messaging.Account{},
		mcpStatus: map[string]MCPStatus{}, mcpGen: map[string]uint64{}, mcpLive: map[string]*mcpLive{},
		mcpRefreshed: map[string]int{},
	}
}

// WithSTS sends the assumes of roles to another address than AWS's: a test's.
func (s *Service) WithSTS(endpoint string) *Service {
	s.stsEndpoint = endpoint

	return s
}

// Connection is one account of an Integration, with whether it still works.
type Connection struct {
	Integration string
	Label       string
	// Account is the account's own name at the service: an email.
	Account string
	Grants  []Grant
	// SignInRequired says the provider refused the refresh token for good.
	SignInRequired bool
	// Address is where the service is and Version what it said it runs when
	// the Connection was made, for an Integration of kind account.
	Address string
	Version string
	// AppID is the id of the app the Connection is, for an Integration that
	// is an app. Not a secret.
	AppID string
	// AppLabel is the app Connection a user Connection signs in with (issue #468): the owner signed in as
	// himself through that app. Empty for every other Connection.
	AppLabel string
	// RoleARN is the role the Connection is and Key the name of the key it is
	// assumed with, for an Integration of kind role.
	RoleARN string
	Key     string
	// Chats says the coordinator may use the Connection in chats.
	Chats bool
	// Proxy is the proxy its requests to its service go through (issue #850); empty goes direct. DialAddress is
	// where they are dialed instead of their host's, as curl's --resolve; empty dials the host.
	Proxy       string
	DialAddress string
	// Session is the state of the account's session, for an Integration of kind device; nil otherwise.
	Session *messaging.State
	// MCP is a remote MCP server's status, for an Integration of kind mcp; nil otherwise. Address is its URL.
	MCP *MCPStatus
	// Access is what the account can really do, action by action, as last read at the service (issue #567).
	Access    orchestration.ConnectionAccess
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Integration is a Definition with what the owner set up for it.
type Integration struct {
	Definition

	// ClientID is the id of the OAuth client it signs in with; empty when
	// none was set, and then nothing can be connected. An app has none: each
	// of its Connections is an app of its own.
	ClientID    string
	Connections []Connection
	// Unready says what the owner must set up before an account is linked, for a device whose service needs more
	// than his phone (Telegram's api_id, issue #1184); empty when nothing is missing.
	Unready string
}

// SignIn is a sign-in in progress. The owner opens URL in a browser on any
// machine and signs in; the browser ends on an address that does not load,
// which they copy and give to Complete with the ID. A sign-in by device code
// has a UserCode instead: the page URL opens asks for it, and Complete waits
// until it was entered. The linking of a messaging account has no URL but a
// Code, the QR code's content until CodeExpires, which Code answers anew
// (device.go); Complete waits until the phone scanned one.
type SignIn struct {
	ID        string
	URL       string
	UserCode  string
	ExpiresIn time.Duration
	Code      string
	// CodeImage is the QR code as a picture, a data URL, for a service that gives no code to draw (Zalo).
	CodeImage   string
	CodeExpires time.Time
	// Ask is what the linking waits for the owner to type instead of a code (Telegram, issue #1184), which Answer
	// gives; nil when it asks nothing.
	Ask *Asked
}

// Asked is a question a linking waits on: messaging.Ask without its answer.
type Asked struct {
	// Field is messaging.AskPhone, AskCode or AskPassword.
	Field string
	Hint  string
	// Again says the last answer was refused.
	Again bool
}

func (s *Service) definition(id string) (Definition, error) {
	for _, d := range s.defs {
		if d.ID == id {
			return d, nil
		}
	}

	return Definition{}, fmt.Errorf("%w: no integration %q signs in with an account", ErrNotFound, id)
}

// Has says whether id is an Integration of this service.
func (s *Service) Has(id string) bool {
	_, err := s.definition(id)

	return err == nil
}

func clientSecretName(integration string) string { return "integration-" + integration + "-client" }

func connectionSecretName(integration, label string) string {
	return "conn-" + integration + "-" + label
}

// List returns every Integration with its client and its Connections.
func (s *Service) List(ctx context.Context) ([]Integration, error) {
	out := make([]Integration, 0, len(s.defs))

	for _, d := range s.defs {
		in := Integration{Definition: d}

		if !d.IsApp() && d.ID != TelegramID {
			client, err := s.store.IntegrationClientOf(ctx, d.ID)
			if err != nil && !errors.Is(err, orchestration.ErrNotFound) {
				return nil, err
			}

			in.ClientID = client.ClientID
		}

		conns, err := s.store.ConnectionsOf(ctx, d.ID)
		if err != nil {
			return nil, err
		}

		in.Connections = make([]Connection, 0, len(conns))
		in.Unready = s.unready(ctx, d)

		for _, c := range conns {
			in.Connections = append(in.Connections, s.view(ctx, d, c))
		}

		out = append(out, in)
	}

	return out, nil
}

// view is a stored Connection with the state of its token set. A secret that
// cannot be described counts as needing a sign-in: nothing can be done with
// the Connection until there is one.
func (s *Service) view(ctx context.Context, d Definition, c orchestration.Connection) Connection {
	out := Connection{
		Integration: c.Integration, Label: c.Label, Account: c.Account, Chats: c.Chats,
		Proxy: c.Proxy, DialAddress: c.DialAddress,
		Address: c.Address, Version: c.Version, AppID: c.AppID, AppLabel: c.AppLabel, Access: c.Access,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}

	if d.IsRole() {
		out.RoleARN, out.Key, out.Address = c.Address, AWSKeyOf(c.Secret), ""
	}

	// What is stored was checked when it was written; a service since removed from the catalog is left out.
	out.Grants, _ = d.ParseGrants(c.Services)

	if d.IsDevice() {
		state := s.deviceState(c.Integration, c.Label)
		out.Session = &state
	}

	if d.IsMCP() {
		out.MCP = s.mcpView(ctx, d, c)
	}

	secret, err := s.vault.Get(ctx, c.Secret)
	// An account's password does not expire: it needs a sign-in when the service refused it the last time.
	out.SignInRequired = err != nil || secret.LoginRequired || secret.KeyMissing || c.SignInFailed ||
		(d.IsApp() && c.User() && !s.appStillSignsIn(ctx, d, c)) || (out.Session != nil && out.Session.NeedsLink()) ||
		(out.MCP != nil && out.MCP.State == mcpclient.StateNeedsSignIn)

	return out
}

// SetClient keeps the client an Integration signs in with, replacing
// the one it had. Connections made with the old client stop refreshing when
// it is another client: they are signed in again. An app has no client: each
// of its Connections is given its own app (issue #311).
func (s *Service) SetClient(ctx context.Context, integration, clientID, clientSecret string) error {
	d, err := s.definition(integration)
	if err != nil {
		return err
	}

	if d.ID == TelegramID {
		return s.setDeviceClient(ctx, d, clientID, clientSecret)
	}

	if d.IsApp() {
		return fmt.Errorf("%w: each account of %s is an app of its own; connect one with its App ID and App Secret: "+
			"`hypomnema integrations connect %s --label LABEL --app-file FILE`", ErrInvalid, d.ID, d.ID)
	}

	clientID, clientSecret = strings.TrimSpace(clientID), strings.TrimSpace(clientSecret)
	if clientID == "" || clientSecret == "" || len(clientID) > maxClientBytes || len(clientSecret) > maxClientBytes ||
		strings.ContainsAny(clientID+clientSecret, " \t\r\n") {
		return fmt.Errorf("%w: a client is its id and its secret, each one line without spaces", ErrInvalid)
	}

	name, payload := clientSecretName(d.ID), vault.Payload{vault.KeyValue: clientSecret}

	_, err = s.vault.Create(ctx, vault.NewSecret{
		Name: name, Kind: vault.KindGeneric, Payload: payload,
		Metadata: map[string]string{"integration": d.ID, "what": "the secret of its OAuth client"},
	})
	if errors.Is(err, vault.ErrConflict) {
		_, err = s.vault.Rotate(ctx, name, payload)
	}

	if err != nil {
		return vaultError(err)
	}

	return s.store.SetIntegrationClient(ctx, d.ID, clientID, name)
}

// oauthClient is an Integration's client with its secret opened.
type oauthClient struct{ id, secret string }

func (s *Service) oauthClient(ctx context.Context, d Definition) (oauthClient, error) {
	client, err := s.store.IntegrationClientOf(ctx, d.ID)
	if errors.Is(err, orchestration.ErrNotFound) {
		return oauthClient{}, fmt.Errorf("%w: %s has no client yet; set one with "+
			"`hypomnema integrations client set %s --client-file FILE`", orchestration.ErrConflict, d.ID, d.ID)
	}

	if err != nil {
		return oauthClient{}, err
	}

	opened, err := s.vault.Open(ctx, client.Secret)
	if err != nil {
		return oauthClient{}, vaultError(err)
	}

	return oauthClient{id: client.ClientID, secret: opened.Payload[vault.KeyValue]}, nil
}

// Begin starts a sign-in for a Connection under a label, asking for the given
// services. A label that exists is signed in again and takes the new grants. chats is the owner's choice of "Use in
// chats" (issue #1412), saved with the Connection once the sign-in completes; nil keeps a label's own, and a new
// label starts as its kind does.
func (s *Service) Begin(ctx context.Context, integration, label string, services []string, chats *bool,
) (SignIn, error) {
	d, err := s.definition(integration)
	if err != nil {
		return SignIn{}, err
	}

	if d.IsApp() {
		return SignIn{}, fmt.Errorf("%w: %s is connected as an app, with no sign-in; to sign in as yourself through "+
			"one of its apps, name the app (`--app LABEL --as-user`)", ErrInvalid, d.ID)
	}

	if d.IsAccount() {
		return SignIn{}, fmt.Errorf("%w: %s is connected with its address, a user name and a password", ErrInvalid, d.ID)
	}

	if d.IsDevice() {
		return s.beginLink(ctx, d, label, chats)
	}

	if d.IsMCP() {
		return s.BeginMCP(ctx, label, MCPClient{})
	}

	if !orchestration.ValidConnectionLabel(label) {
		return SignIn{}, fmt.Errorf("%w: a label is lower-case letters, digits and dashes, such as work", ErrInvalid)
	}

	asked, err := d.ParseGrants(services)
	if err != nil {
		return SignIn{}, err
	}

	client, err := s.oauthClient(ctx, d)
	if err != nil {
		return SignIn{}, err
	}

	// PKCE and a state, kept here until the owner brings the address back, as Hermes keeps them between its
	// two commands (google_oauth_pending.json) and as the Codex login in this repository does.
	verifier := base64.RawURLEncoding.EncodeToString(randomBytes(64))
	challenge := sha256.Sum256([]byte(verifier))
	pending := &signIn{
		def: d, label: label, asked: asked, state: hex.EncodeToString(randomBytes(16)), verifier: verifier,
		started: s.clock.Now(), chats: chats,
	}

	query := url.Values{
		// offline and consent make Google send a refresh token every time (Hermes; the Antigravity login).
		"access_type":           {"offline"},
		"prompt":                {"consent"},
		"client_id":             {client.id},
		"redirect_uri":          {redirect},
		"response_type":         {"code"},
		"scope":                 {strings.Join(d.scopes(asked), " ")},
		"state":                 {pending.state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}

	id := s.newID("signin")

	s.mu.Lock()
	defer s.mu.Unlock()

	for old, p := range s.signIns {
		if pending.started.Sub(p.started) > signInTimeout {
			delete(s.signIns, old)
		}
	}

	s.signIns[id] = pending

	return SignIn{ID: id, URL: d.AuthURL + "?" + query.Encode(), ExpiresIn: signInTimeout}, nil
}

// Complete finishes a sign-in with the address the browser ended on and
// stores it: a new Connection, or new tokens and grants for the label's.
func (s *Service) Complete(ctx context.Context, integration, id, pasted string) (Connection, error) {
	s.mu.Lock()
	pending, ok := s.signIns[id]
	s.mu.Unlock()

	if !ok || pending.def.ID != integration || s.clock.Now().Sub(pending.started) > signInTimeout {
		return Connection{}, fmt.Errorf("%w: no sign-in %q is waiting; it was completed, is older than %d minutes, "+
			"or the control plane restarted. Start it again", ErrNotFound, id, int(signInTimeout.Minutes()))
	}

	if pending.device != nil {
		return s.completeDevice(ctx, id, pending, pasted)
	}

	if pending.link != nil {
		return s.completeLink(ctx, id, pending, strings.TrimSpace(pasted))
	}

	if pending.mcp != nil {
		return s.completeMCP(ctx, id, pending)
	}

	d := pending.def

	code, err := subscription.CallbackCode(pasted, pending.state)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %w", ErrSignInFailed, err)
	}

	// A code is spent by its first exchange, so the sign-in is too.
	s.mu.Lock()
	delete(s.signIns, id)
	s.mu.Unlock()

	client, err := s.oauthClient(ctx, d)
	if err != nil {
		return Connection{}, err
	}

	tokens, err := s.token(ctx, d, client, "exchanging the code for tokens", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirect},
		"code_verifier": {pending.verifier},
	})
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %w", ErrSignInFailed, err)
	}

	if tokens.RefreshToken == "" {
		return Connection{}, fmt.Errorf("%w: %s gave no refresh token; remove Hypomnema's access in the account's "+
			"security settings, then sign in again", ErrSignInFailed, d.Name)
	}

	grants := d.granted(pending.asked, strings.Fields(tokens.Scope))
	if len(grants) == 0 {
		return Connection{}, fmt.Errorf("%w: none of the services asked for was allowed on the consent page",
			ErrSignInFailed)
	}

	account, err := s.account(ctx, d, tokens.AccessToken)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %w", ErrSignInFailed, err)
	}

	login := vault.Refreshed{
		Payload: vault.Payload{
			vault.KeyAccessToken: tokens.AccessToken, vault.KeyRefreshToken: tokens.RefreshToken,
		},
		AccessTokenExpiresAt: s.expiry(tokens),
	}

	return s.save(ctx, d, pending.label, account, grants, login, pending.chats)
}

func (s *Service) save(
	ctx context.Context, d Definition, label, account string, grants []Grant, login vault.Refreshed, chats *bool,
) (Connection, error) {
	name := connectionSecretName(d.ID, label)

	_, err := s.vault.Get(ctx, name)

	switch {
	case err == nil:
		_, err = s.vault.RotateTokenSet(ctx, name, login)
	case errors.Is(err, vault.ErrNotFound):
		_, err = s.vault.Create(ctx, vault.NewSecret{
			Name: name, Kind: vault.KindOAuthTokenSet, Payload: login.Payload,
			Metadata:             map[string]string{"integration": d.ID, "connection": label, "account": account},
			AccessTokenExpiresAt: login.AccessTokenExpiresAt,
		})
	}

	if err != nil {
		return Connection{}, vaultError(err)
	}

	services := make([]string, 0, len(grants))
	for _, g := range grants {
		services = append(services, g.String())
	}

	saved, err := s.store.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: d.ID, Label: label, Account: account, Secret: name, Services: services,
	}, chats)
	if err != nil {
		return Connection{}, err
	}

	return s.checked(ctx, d, saved), nil
}

// SetChats says whether the coordinator may use a Connection in chats.
func (s *Service) SetChats(ctx context.Context, integration, label string, allowed bool) (Connection, error) {
	d, err := s.definition(integration)
	if err != nil {
		return Connection{}, err
	}

	changed, err := s.store.SetConnectionChats(ctx, d.ID, label, allowed)
	if err != nil {
		return Connection{}, err
	}

	return s.view(ctx, d, changed), nil
}

// SetWorkers turns on or off the switch that gives a remote MCP server to every worker (issue #1772, PR 9), beside
// the one for chats; a Connection of another kind has none.
func (s *Service) SetWorkers(ctx context.Context, integration, label string, on bool) (Connection, error) {
	d, err := s.definition(integration)
	if err != nil {
		return Connection{}, err
	}

	if !d.IsMCP() {
		return Connection{}, fmt.Errorf("%w: only a remote MCP server (mcp:<name>) is given to every worker",
			ErrInvalid)
	}

	changed, err := s.store.SetConnectionWorkers(ctx, d.ID, label, on)
	if err != nil {
		return Connection{}, err
	}

	return s.view(ctx, d, changed), nil
}

// SetProxy sets the proxy a Connection's requests to its service go through (issue #850); empty clears it. A
// Connection signed in with its own address is signed in again through it at its next request.
func (s *Service) SetProxy(ctx context.Context, integration, label, proxy string) (Connection, error) {
	d, err := s.definition(integration)
	if err != nil {
		return Connection{}, err
	}

	changed, err := s.store.SetConnectionProxy(ctx, d.ID, label, proxy)
	if err != nil {
		return Connection{}, err
	}

	s.dropAccount(d.ID, label)

	return s.view(ctx, d, changed), nil
}

// SetDialAddress sets where a Connection's requests are dialed instead of their host's (issue #850), as
// curl's --resolve; empty clears it. A Connection signed in with its own address signs in again at its next
// request.
func (s *Service) SetDialAddress(ctx context.Context, integration, label, dial string) (Connection, error) {
	d, err := s.definition(integration)
	if err != nil {
		return Connection{}, err
	}

	changed, err := s.store.SetConnectionDialAddress(ctx, d.ID, label, dial)
	if err != nil {
		return Connection{}, err
	}

	s.dropAccount(d.ID, label)

	return s.view(ctx, d, changed), nil
}

// Token is a Connection's access token, for a caller inside the control plane
// that hands it on. The caller keeps it out of logs and errors.
type Token struct {
	AccessToken string
	// ExpiresAt is when it ends; zero when the provider did not say.
	ExpiresAt time.Time
	// ClientID is the app's id, for an Integration that is an app: its tool
	// will not run on a token without it. Not a secret.
	ClientID string
}

// Token returns a Connection's access token, refreshed first when it has
// less than its Integration's lead left (two minutes, Lark's person five). ErrSignInRequired when the provider refused the
// refresh token for good.
func (s *Service) Token(ctx context.Context, integration, label string) (Token, error) {
	d, err := s.definition(integration)
	if err != nil {
		return Token{}, err
	}

	conn, err := s.store.ConnectionOf(ctx, d.ID, label)
	if err != nil {
		return Token{}, err
	}

	if d.IsApp() && conn.User() {
		return s.userToken(ctx, d, conn)
	}

	if d.IsApp() {
		return s.appToken(ctx, d, conn)
	}

	if d.IsAccount() {
		session, err := s.accountSession(ctx, d, conn)

		return Token{AccessToken: session.access}, err
	}

	if d.IsDevice() {
		return Token{}, fmt.Errorf("%w: a %s account is linked as a device and has no token", ErrInvalid, d.Name)
	}

	if d.IsMCP() {
		return Token{}, fmt.Errorf("%w: an MCP server is spoken to by the control plane and gives no token", ErrInvalid)
	}

	opened, err := s.vault.Open(ctx, conn.Secret)
	if err != nil {
		return Token{}, vaultError(err)
	}

	if fresh(opened, s.clock.Now(), d.lead()) {
		return tokenOf(opened), nil
	}

	if opened.LoginRequired {
		return Token{}, fmt.Errorf("%w: %s:%s", ErrSignInRequired, d.ID, label)
	}

	opened, err = s.vault.Refresh(ctx, conn.Secret, opened.Version, func(ctx context.Context, current vault.Payload,
	) (vault.Refreshed, error) {
		return s.refresh(ctx, d, current)
	})
	if errors.Is(err, vault.ErrLoginRequired) {
		return Token{}, fmt.Errorf("%w: %s:%s", ErrSignInRequired, d.ID, label)
	}

	if err != nil {
		return Token{}, fmt.Errorf("refreshing the token of %s:%s: %w", d.ID, label, err)
	}

	return tokenOf(opened), nil
}

func fresh(o vault.Opened, now time.Time, lead time.Duration) bool {
	return o.Payload[vault.KeyAccessToken] != "" && o.AccessTokenExpiresAt != nil &&
		o.AccessTokenExpiresAt.Sub(now) > lead
}

func tokenOf(o vault.Opened) Token {
	t := Token{AccessToken: o.Payload[vault.KeyAccessToken]}
	if o.AccessTokenExpiresAt != nil {
		t.ExpiresAt = *o.AccessTokenExpiresAt
	}

	return t
}

// refresh is the vault.RefreshFunc of an Integration: a provider that sends
// no new refresh token keeps the old one, as Google does.
func (s *Service) refresh(ctx context.Context, d Definition, current vault.Payload) (vault.Refreshed, error) {
	client, err := s.oauthClient(ctx, d)
	if err != nil {
		return vault.Refreshed{}, err
	}

	tokens, err := s.token(ctx, d, client, "refreshing the token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {current[vault.KeyRefreshToken]},
	})
	if err != nil {
		return vault.Refreshed{}, err
	}

	kept := tokens.RefreshToken
	if kept == "" {
		kept = current[vault.KeyRefreshToken]
	}

	return vault.Refreshed{
		Payload:              vault.Payload{vault.KeyAccessToken: tokens.AccessToken, vault.KeyRefreshToken: kept},
		AccessTokenExpiresAt: s.expiry(tokens),
	}, nil
}

// Disconnect forgets a Connection and its tokens, after asking the provider
// to end them (Hermes' revoke). A provider that cannot be reached does not
// keep the Connection here: the owner can still remove the access in the
// account's own settings, and the answer says so. An app's Connection holds
// no token at the service, so nothing is left there to end: its secret is
// removed from the vault (forgetApp).
func (s *Service) Disconnect(ctx context.Context, integration, label string) (revoked bool, err error) {
	d, err := s.definition(integration)
	if err != nil {
		return false, err
	}

	conn, err := s.store.ConnectionOf(ctx, d.ID, label)
	if errors.Is(err, orchestration.ErrNotFound) && d.IsMCP() {
		// A removal whose headers could not be deleted is finished by the next one.
		if left, ferr := s.forgetMCPHeaders(ctx, d, label); ferr != nil || left {
			return left, ferr
		}
	}

	if err != nil {
		return false, err
	}

	if d.IsApp() && conn.User() {
		return s.forgetUser(ctx, d, conn)
	}

	if d.IsApp() {
		return true, s.forgetApp(ctx, d, conn)
	}

	if d.IsAccount() {
		return true, s.forgetAccount(ctx, d, conn)
	}

	if d.IsRole() {
		return true, s.forgetRole(ctx, d, conn)
	}

	if d.IsDevice() {
		return s.forgetDevice(ctx, d, conn)
	}

	if d.IsMCP() {
		return true, s.forgetMCP(ctx, d, conn)
	}

	if opened, err := s.vault.Open(ctx, conn.Secret); err == nil {
		revoked = s.revoke(ctx, d, opened.Payload[vault.KeyRefreshToken]) == nil
	}

	if _, err := s.store.RemoveConnection(ctx, d.ID, label); err != nil {
		return false, err
	}

	if err := s.vault.Delete(ctx, conn.Secret); err != nil && !errors.Is(err, vault.ErrNotFound) {
		return revoked, vaultError(err)
	}

	return revoked, nil
}

type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

func (s *Service) expiry(t tokenAnswer) time.Time {
	if t.ExpiresIn <= 0 {
		return time.Time{}
	}

	return s.clock.Now().Add(secondsOf(t.ExpiresIn))
}

func secondsOf(n int64) time.Duration { return time.Duration(n) * time.Second }

// token calls the provider's token endpoint. A grant refused for good
// (invalid_grant: revoked, expired, or the password changed) wraps
// vault.ErrLoginRejected. Its errors hold the status and the error code only:
// the body may repeat a token.
func (s *Service) token(ctx context.Context, d Definition, client oauthClient, doing string, form url.Values,
) (tokenAnswer, error) {
	form.Set("client_id", client.id)
	form.Set("client_secret", client.secret)

	status, body, err := s.post(ctx, d.TokenURL, form)
	if err != nil {
		return tokenAnswer{}, fmt.Errorf("%s: %w", doing, err)
	}

	if status != http.StatusOK {
		code := errorCode(body)

		err := fmt.Errorf("%s: status %d %s", doing, status, code)
		if code == "invalid_grant" {
			return tokenAnswer{}, fmt.Errorf("%w: %w", vault.ErrLoginRejected, err)
		}

		return tokenAnswer{}, err
	}

	var answer tokenAnswer
	if err := json.Unmarshal(body, &answer); err != nil || answer.AccessToken == "" {
		return tokenAnswer{}, fmt.Errorf("%s: the answer lacks an access token", doing)
	}

	return answer, nil
}

// account reads whose account signed in.
func (s *Service) account(ctx context.Context, d Definition, accessToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.UserInfoURL, nil)
	if err != nil {
		return "", fmt.Errorf("reading who signed in: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)

	status, body, err := s.do(req)
	if err != nil {
		return "", fmt.Errorf("reading who signed in: %w", err)
	}

	var user struct {
		Email string `json:"email"`
	}

	if status != http.StatusOK || json.Unmarshal(body, &user) != nil || user.Email == "" {
		return "", fmt.Errorf("reading who signed in: status %d, and no email in the answer", status)
	}

	return user.Email, nil
}

func (s *Service) revoke(ctx context.Context, d Definition, token string) error {
	if d.RevokeURL == "" || token == "" {
		return errors.New("nothing to revoke")
	}

	status, _, err := s.post(ctx, d.RevokeURL, url.Values{"token": {token}})
	if err != nil {
		return err
	}

	if status != http.StatusOK {
		return fmt.Errorf("revoking: status %d", status)
	}

	return nil
}

func (s *Service) post(ctx context.Context, address string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, fmt.Errorf("building the request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return s.do(req)
}

// do sends a request and returns the status and the answer. Its errors hold
// neither the request nor the answer.
func (s *Service) do(req *http.Request) (int, []byte, error) {
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // net/http would repeat the address, and with it a query.
		}

		return 0, nil, fmt.Errorf("calling %s: %w", req.URL.Host, err)
	}
	defer resp.Body.Close() //nolint:errcheck // The answer was read or the read failed; closing adds nothing.

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("reading the answer of %s: %w", req.URL.Host, err)
	}

	return resp.StatusCode, body, nil
}

// errorCode is the "error" of an OAuth error body when it is a short word,
// and nothing otherwise: a body is not trusted to hold no token.
func errorCode(body []byte) string {
	var parsed struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(body, &parsed) != nil || len(parsed.Error) > 64 || strings.ContainsAny(parsed.Error, " \t\r\n") {
		return ""
	}

	return parsed.Error
}

// vaultError turns the vault's errors into the ones the APIs answer with. The
// vault's errors never carry a value.
func vaultError(err error) error {
	switch {
	case errors.Is(err, vault.ErrNotConfigured):
		return fmt.Errorf("%w: the vault has no key, so no sign-in can be kept; set HYPOMNEMA_VAULT_KEYS "+
			"(see `hypomnema secrets keygen`)", orchestration.ErrUnavailable)
	case errors.Is(err, vault.ErrInvalid):
		return fmt.Errorf("%w: %w", orchestration.ErrInvalid, err)
	default:
		return fmt.Errorf("the vault: %w", err)
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails on supported platforms.

	return b
}

// Tools are the tools a node of a system is told to have: the tool of each
// Integration that has a Connection (internal/shared/agenttool), when it has
// a release for that system. An Integration nobody signed in to asks nothing
// of a node. A list that cannot be read is left out: the node keeps what it
// has.
func (s *Service) Tools(ctx context.Context, os, arch string) []nodeproto.Tool {
	var out []nodeproto.Tool

	for _, d := range s.defs {
		def, ok := agenttool.Of(d.ID)
		if !ok {
			continue
		}

		tool, ok := def.For(os, arch)
		if !ok {
			continue
		}

		conns, err := s.store.ConnectionsOf(ctx, d.ID)
		if err != nil || len(conns) == 0 {
			continue
		}

		out = append(out, tool)
	}

	return out
}
