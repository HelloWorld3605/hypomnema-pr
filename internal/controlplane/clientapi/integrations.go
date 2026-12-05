package clientapi

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// Integrations that sign in with an account (issue #103). Every token reads
// them; only the owner sets a client, signs an account in or forgets one. No
// token and no client secret is in an answer: the API hands a secret over and
// never gets one back (issue #66).

// Integrations is what the API asks of the service that signs accounts in.
type Integrations interface {
	List(ctx context.Context) ([]integration.Integration, error)
	SetClient(ctx context.Context, id, clientID, clientSecret string) error
	// chats, here and below, is the owner's choice of "Use in chats" while connecting (issue #1412); nil when he
	// made none.
	Begin(ctx context.Context, id, label string, services []string, chats *bool) (integration.SignIn, error)
	// BeginAsUser starts the owner's own sign-in to an app Integration through one of its app Connections.
	BeginAsUser(ctx context.Context, id, label, app string, chats *bool) (integration.SignIn, error)
	Complete(ctx context.Context, id, signInID, pasted string) (integration.Connection, error)
	// Code answers the current QR code of a linking in progress, for an Integration of kind device.
	Code(ctx context.Context, id, signInID string) (integration.SignIn, error)
	// LinkByPhone starts linking an account by its phone number, for a service that also links so (Telegram).
	LinkByPhone(ctx context.Context, id, label string, chats *bool) (integration.SignIn, error)
	// Answer gives a linking in progress what it asks the owner to type (issue #1184).
	Answer(ctx context.Context, id, signInID, value string) (integration.SignIn, error)
	// Connect connects an Integration that is an app: each Connection is an app of its own.
	Connect(ctx context.Context, id, label string, app integration.App) (integration.Connection, error)
	// ConnectAccount connects an Integration of kind account: an address, a user name and a password.
	ConnectAccount(ctx context.Context, id, label string, a integration.Account) (integration.Connection, error)
	// ConnectRole connects an Integration of kind role: a role of an AWS account and the key that assumes it.
	ConnectRole(ctx context.Context, id, label string, r integration.Role) (integration.Connection, error)
	// ConnectMCP adds a remote MCP server (issue #1772): its address, its headers and its timeouts.
	ConnectMCP(ctx context.Context, id, label string, m integration.MCPServer) (integration.Connection, error)
	// BeginMCP starts the owner's OAuth sign-in to a remote MCP server, with a client registered by hand or none.
	BeginMCP(ctx context.Context, label string, client integration.MCPClient) (integration.SignIn, error)
	Disconnect(ctx context.Context, id, label string) (revoked bool, err error)
	// SetChats says whether the coordinator may use a Connection in chats.
	SetChats(ctx context.Context, id, label string, allowed bool) (integration.Connection, error)
	SetWorkers(ctx context.Context, id, label string, on bool) (integration.Connection, error)
	// SetProxy sets the proxy a Connection's requests go through (issue #850); empty clears it.
	SetProxy(ctx context.Context, id, label, proxy string) (integration.Connection, error)
	// SetDialAddress sets where a Connection's requests are dialed instead of their host's; empty clears it.
	SetDialAddress(ctx context.Context, id, label, dial string) (integration.Connection, error)
	// Check reads again what a Connection's account can do at the service (issue #567).
	Check(ctx context.Context, id, label string) (integration.Connection, error)
	// MCPTools are the tools of a remote MCP server agents are given (issue #1772), each an action of its Connection.
	MCPTools(ctx context.Context, label string) ([]integration.MCPTool, error)
}

// WithIntegrations sets the service that signs accounts in.
func (s *Server) WithIntegrations(i Integrations) *Server {
	s.integrations = i

	return s
}

// errNoIntegrations answers when the control plane wired no such service.
var errNoIntegrations = fmt.Errorf("%w: this control plane signs no accounts in", orchestration.ErrUnavailable)

func toIntegrationConnection(c integration.Connection) openapi.IntegrationConnection {
	out := openapi.IntegrationConnection{
		Integration: c.Integration, Label: c.Label, Account: c.Account, Services: make([]string, 0, len(c.Grants)),
		SignInRequired: c.SignInRequired, Chats: c.Chats, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		Address: opt(c.Address), Version: opt(c.Version), AppId: opt(c.AppID), App: opt(c.AppLabel),
		RoleArn: opt(c.RoleARN), Key: opt(c.Key), Proxy: opt(c.Proxy), DialAddress: opt(c.DialAddress),
		Cannot: []openapi.ConnectionCannot{},
	}

	for _, no := range serviceproxy.CannotOf(c.Integration, c.Access) {
		out.Cannot = append(out.Cannot, openapi.ConnectionCannot{
			Action: no.Action.ID, Service: no.Action.Service, Name: no.Action.Name, Reason: no.Reason,
		})
	}

	if st := c.Session; st != nil {
		out.Session = &openapi.DeviceSession{State: openapi.DeviceSessionState(st.Status), Reason: opt(st.Reason)}
		if p := st.PhoneSync; p != nil {
			out.Session.PhoneSync = &openapi.PhoneSync{
				Stage: openapi.PhoneSyncStage(p.Stage), Reason: opt(p.Reason), Messages: p.Messages, Chats: p.Chats,
				Skipped: p.Skipped, At: p.At,
			}
		}
		if !st.Until.IsZero() {
			out.Session.Until = &st.Until
		}
	}

	if m := c.MCP; m != nil {
		out.Mcp = &openapi.McpServerStatus{
			State: openapi.McpServerStatusState(m.State), Reason: opt(m.Reason), Protocol: opt(m.Protocol),
			Tools: append([]string{}, m.Tools...), Headers: append([]string{}, m.Headers...),
			ConnectTimeoutSeconds: int(m.ConnectTimeout.Seconds()), CallTimeoutSeconds: int(m.CallTimeout.Seconds()),
			Auth: openapi.McpServerStatusAuth(m.Auth), Issuer: opt(m.Issuer), Workers: m.Workers,
		}
		if len(m.ToolsInclude) > 0 {
			out.Mcp.ToolsInclude = new(append([]string{}, m.ToolsInclude...))
		}
		if len(m.ToolsExclude) > 0 {
			out.Mcp.ToolsExclude = new(append([]string{}, m.ToolsExclude...))
		}
		if !m.CheckedAt.IsZero() {
			out.Mcp.CheckedAt = &m.CheckedAt
		}
		if ev := m.Events; ev != nil {
			out.Mcp.Events = &openapi.McpEventsStatus{
				On: ev.On, State: openapi.McpEventsStatusState(ev.State), Reason: opt(ev.Reason),
				Events: append([]string{}, ev.Events...), Bots: append([]string{}, ev.Bots...),
				Delivered: ev.Delivered, Skipped: ev.Skipped,
			}
			if !ev.RefreshBefore.IsZero() {
				out.Mcp.Events.RefreshBefore = &ev.RefreshBefore
			}
			if !ev.LastEventAt.IsZero() {
				out.Mcp.Events.LastEventAt = &ev.LastEventAt
			}
		}
	}

	if !c.Access.CheckedAt.IsZero() {
		out.AccessCheckedAt = &c.Access.CheckedAt
	}

	for _, g := range c.Grants {
		out.Services = append(out.Services, g.String())
	}

	return out
}

func toIntegration(i integration.Integration) openapi.Integration {
	out := openapi.Integration{
		Id: i.ID, Name: i.Name, Kind: openapi.IntegrationKind(i.CredentialKind()),
		Services:    make([]string, 0, len(i.Services)),
		Connections: make([]openapi.IntegrationConnection, 0, len(i.Connections)),
	}
	if i.ClientID != "" {
		out.ClientId = &i.ClientID
	}

	out.Unready = opt(i.Unready)

	for _, s := range i.Services {
		out.Services = append(out.Services, s.Name)
	}

	for _, c := range i.Connections {
		out.Connections = append(out.Connections, toIntegrationConnection(c))
	}

	return out
}

// ListIntegrations returns the Integrations with their Connections.
func (s *Server) ListIntegrations(ctx context.Context, _ openapi.ListIntegrationsRequestObject,
) (openapi.ListIntegrationsResponseObject, error) {
	out := openapi.ListIntegrations200JSONResponse{Data: []openapi.Integration{}}
	if s.integrations == nil {
		return out, nil
	}

	all, err := s.integrations.List(ctx)
	if err != nil {
		return nil, err
	}

	for _, i := range all {
		out.Data = append(out.Data, toIntegration(i))
	}

	return out, nil
}

// PutIntegrationClient keeps an Integration's OAuth or Telegram client.
// Telegram credentials and OAuth client secrets never leave the vault through this API.
func (s *Server) PutIntegrationClient(ctx context.Context, req openapi.PutIntegrationClientRequestObject,
) (openapi.PutIntegrationClientResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	if err := s.integrations.SetClient(ctx, req.Integration, req.Body.ClientId, val(req.Body.ClientSecret)); err != nil {
		return nil, err
	}

	all, err := s.integrations.List(ctx)
	if err != nil {
		return nil, err
	}

	for _, i := range all {
		if i.ID == req.Integration {
			return openapi.PutIntegrationClient200JSONResponse(toIntegration(i)), nil
		}
	}

	return nil, fmt.Errorf("%w: integration %q", orchestration.ErrNotFound, req.Integration)
}

// BeginIntegrationSignIn starts a sign-in and answers with its link: an
// account's, or with app the owner's own through that app Connection, which
// has a code to enter (issue #468).
func (s *Server) BeginIntegrationSignIn(ctx context.Context, req openapi.BeginIntegrationSignInRequestObject,
) (openapi.BeginIntegrationSignInResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	var (
		started integration.SignIn
		err     error
	)

	if req.Integration == integration.MCPID {
		started, err = s.integrations.BeginMCP(ctx, req.Body.Label, integration.MCPClient{
			ID: val(req.Body.ClientId), Secret: val(req.Body.ClientSecret),
		})
	} else if app := val(req.Body.App); app != "" {
		started, err = s.integrations.BeginAsUser(ctx, req.Integration, req.Body.Label, app, req.Body.Chats)
	} else if val(req.Body.Flow) == openapi.NewSignInFlowPhone {
		started, err = s.integrations.LinkByPhone(ctx, req.Integration, req.Body.Label, req.Body.Chats)
	} else {
		started, err = s.integrations.Begin(ctx, req.Integration, req.Body.Label, val(req.Body.Services), req.Body.Chats)
	}

	if err != nil {
		return nil, err
	}

	return openapi.BeginIntegrationSignIn200JSONResponse(toSignIn(started)), nil
}

func toSignIn(in integration.SignIn) openapi.SignIn {
	out := openapi.SignIn{
		Id: in.ID, Url: in.URL, UserCode: opt(in.UserCode), QrCode: opt(in.Code), QrImage: opt(in.CodeImage),
		ExpiresInSeconds: int(in.ExpiresIn.Seconds()),
	}
	if (in.Code != "" || in.CodeImage != "") && !in.CodeExpires.IsZero() {
		out.QrExpiresAt = &in.CodeExpires
	}

	if in.Ask != nil {
		out.Ask = &openapi.SignInAsk{
			Field: openapi.SignInAskField(in.Ask.Field), Hint: opt(in.Ask.Hint), Again: in.Ask.Again,
		}
	}

	return out
}

// AnswerIntegrationSignIn gives a linking in progress what it asks the owner to type (issue #1184): his phone
// number, the code sent to it, or his two-step password. The answer is not logged.
func (s *Server) AnswerIntegrationSignIn(ctx context.Context, req openapi.AnswerIntegrationSignInRequestObject,
) (openapi.AnswerIntegrationSignInResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	next, err := s.integrations.Answer(ctx, req.Integration, req.SignInId, val(req.Body.Value))
	if err != nil {
		return nil, err
	}

	return openapi.AnswerIntegrationSignIn200JSONResponse(toSignIn(next)), nil
}

// GetIntegrationSignIn answers the current QR code of a linking in progress (issue #615).
func (s *Server) GetIntegrationSignIn(ctx context.Context, req openapi.GetIntegrationSignInRequestObject,
) (openapi.GetIntegrationSignInResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	current, err := s.integrations.Code(ctx, req.Integration, req.SignInId)
	if err != nil {
		return nil, err
	}

	return openapi.GetIntegrationSignIn200JSONResponse(toSignIn(current)), nil
}

// CompleteIntegrationSignIn finishes a sign-in with the address the browser
// ended on, or, for one by device code, by waiting until the owner entered
// it. The address holds the code, so it is not logged.
func (s *Server) CompleteIntegrationSignIn(ctx context.Context, req openapi.CompleteIntegrationSignInRequestObject,
) (openapi.CompleteIntegrationSignInResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	conn, err := s.integrations.Complete(ctx, req.Integration, req.SignInId, val(req.Body.Callback))
	if err != nil {
		return nil, err
	}

	return openapi.CompleteIntegrationSignIn200JSONResponse(toIntegrationConnection(conn)), nil
}

// PutIntegrationConnection connects an Integration of kind app under a
// label with the app's id and secret, one of kind account when the body
// gives its address, user name and password, and a remote MCP server with its
// address, headers and timeouts. No secret is logged or in the answer.
func (s *Server) PutIntegrationConnection(ctx context.Context, req openapi.PutIntegrationConnectionRequestObject,
) (openapi.PutIntegrationConnectionResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	var (
		conn integration.Connection
		err  error
	)

	var b openapi.NewAccountConnection
	if req.Body != nil {
		b = *req.Body
	}

	switch {
	case req.Integration == integration.MCPID:
		server := integration.MCPServer{
			URL: val(b.Address), ConnectTimeout: seconds(b.ConnectTimeoutSeconds),
			CallTimeout: seconds(b.CallTimeoutSeconds), Chats: b.Chats,
		}
		if b.Headers != nil {
			server.Headers = *b.Headers
		}

		if b.Auth != nil {
			server.Auth = new(string(*b.Auth))
		}

		server.ToolsInclude, server.ToolsExclude, server.Events = b.ToolsInclude, b.ToolsExclude, b.Events
		server.Workers = b.Workers

		conn, err = s.integrations.ConnectMCP(ctx, req.Integration, req.Label, server)
	case val(b.RoleArn) != "" || val(b.Key) != "":
		conn, err = s.integrations.ConnectRole(ctx, req.Integration, req.Label, integration.Role{
			ARN: val(b.RoleArn), Key: val(b.Key), AccessKeyID: val(b.AccessKeyId),
			SecretAccessKey: val(b.SecretAccessKey), Chats: b.Chats,
		})
	case val(b.Address) != "" || val(b.Username) != "" || val(b.Password) != "":
		conn, err = s.integrations.ConnectAccount(ctx, req.Integration, req.Label, integration.Account{
			Address: val(b.Address), User: val(b.Username), Password: val(b.Password), Proxy: val(b.Proxy),
			DialAddress: val(b.DialAddress), Chats: b.Chats,
		})
	default:
		conn, err = s.integrations.Connect(ctx, req.Integration, req.Label, integration.App{
			ID: val(b.AppId), Secret: val(b.AppSecret), Chats: b.Chats,
		})
	}

	if err != nil {
		return nil, err
	}

	return openapi.PutIntegrationConnection200JSONResponse(toIntegrationConnection(conn)), nil
}

// seconds is a number of seconds given as a duration; nil when none was given.
func seconds(n *int) *time.Duration {
	if n == nil {
		return nil
	}

	d := time.Duration(*n) * time.Second

	return &d
}

// PatchIntegrationConnection says whether the coordinator may use a
// Connection in chats, whether a remote MCP server is given to every worker
// (issue #1772, PR 9), and sets the proxy its requests go through (issue
// #850). What the body leaves out stays.
func (s *Server) PatchIntegrationConnection(ctx context.Context, req openapi.PatchIntegrationConnectionRequestObject,
) (openapi.PatchIntegrationConnectionResponseObject, error) {
	if req.Body.Chats == nil && req.Body.Workers == nil && req.Body.Proxy == nil && req.Body.DialAddress == nil {
		return nil, fmt.Errorf("%w: say chats, workers, proxy or dial_address", orchestration.ErrInvalid)
	}

	// A git host's Connection may be used in chats too: a Bot reads GitHub with it through the service proxy
	// (issue #685). Its token lives with the git hosts, so the switch is set on the Connection itself.
	if _, err := s.svc.GitHostOf(ctx, req.Integration); err == nil {
		if req.Body.Workers != nil {
			return nil, fmt.Errorf("%w: only a remote MCP server (mcp:<name>) is given to every worker",
				orchestration.ErrInvalid)
		}

		conn, err := s.svc.ConnectionOf(ctx, req.Integration, req.Label)
		if err == nil && req.Body.Chats != nil {
			conn, err = s.svc.SetConnectionChats(ctx, req.Integration, req.Label, *req.Body.Chats)
		}

		if err == nil && req.Body.Proxy != nil {
			conn, err = s.svc.SetConnectionProxy(ctx, req.Integration, req.Label, *req.Body.Proxy)
		}

		if err == nil && req.Body.DialAddress != nil {
			conn, err = s.svc.SetConnectionDialAddress(ctx, req.Integration, req.Label, *req.Body.DialAddress)
		}

		if err != nil {
			return nil, err
		}

		return openapi.PatchIntegrationConnection200JSONResponse(toIntegrationConnection(integration.Connection{
			Integration: conn.Integration, Label: conn.Label, Account: conn.Account, Chats: conn.Chats,
			Proxy: conn.Proxy, DialAddress: conn.DialAddress, CreatedAt: conn.CreatedAt, UpdatedAt: conn.UpdatedAt,
		})), nil
	}

	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	var (
		conn integration.Connection
		err  error
	)

	if req.Body.Workers != nil {
		if conn, err = s.integrations.SetWorkers(ctx, req.Integration, req.Label, *req.Body.Workers); err != nil {
			return nil, err
		}
	}

	if req.Body.Chats != nil {
		if conn, err = s.integrations.SetChats(ctx, req.Integration, req.Label, *req.Body.Chats); err != nil {
			return nil, err
		}
	}

	if req.Body.Proxy != nil {
		if conn, err = s.integrations.SetProxy(ctx, req.Integration, req.Label, *req.Body.Proxy); err != nil {
			return nil, err
		}
	}

	if req.Body.DialAddress != nil {
		if conn, err = s.integrations.SetDialAddress(ctx, req.Integration, req.Label, *req.Body.DialAddress); err != nil {
			return nil, err
		}
	}

	return openapi.PatchIntegrationConnection200JSONResponse(toIntegrationConnection(conn)), nil
}

// CheckIntegrationConnection reads again what a Connection's account can do: the owner's "Check again".
func (s *Server) CheckIntegrationConnection(ctx context.Context, req openapi.CheckIntegrationConnectionRequestObject,
) (openapi.CheckIntegrationConnectionResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	conn, err := s.integrations.Check(ctx, req.Integration, req.Label)
	if err != nil {
		return nil, err
	}

	return openapi.CheckIntegrationConnection200JSONResponse(toIntegrationConnection(conn)), nil
}

// DeleteIntegrationConnection forgets a Connection and its tokens.
func (s *Server) DeleteIntegrationConnection(ctx context.Context, req openapi.DeleteIntegrationConnectionRequestObject,
) (openapi.DeleteIntegrationConnectionResponseObject, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	revoked, err := s.integrations.Disconnect(ctx, req.Integration, req.Label)
	if err != nil {
		return nil, err
	}

	return openapi.DeleteIntegrationConnection200JSONResponse{Revoked: revoked}, nil
}

// Messaging is what the API asks of the messaging accounts linked as devices (issue #631).
type Messaging interface {
	Chats(ctx context.Context, integration, label string, limit int) ([]messaging.Chat, error)
	Messages(ctx context.Context, integration, label string, q messaging.Query) ([]messaging.Message, error)
	Media(ctx context.Context, integration, label, chat, id string) (messaging.Media, error)
	Backfill(ctx context.Context, integration, label, chat string, count int) (messaging.Backfilled, error)
	SyncFromPhone(ctx context.Context, integration, label string) error
}

// WithMessaging sets the service that reads the messaging accounts' kept chats.
func (s *Server) WithMessaging(m Messaging) *Server {
	s.messaging = m

	return s
}

var errNoMessaging = fmt.Errorf("%w: this control plane keeps no messaging accounts", orchestration.ErrUnavailable)

// ListMessagingChats lists the chats kept of a messaging account, the latest first.
func (s *Server) ListMessagingChats(ctx context.Context, req openapi.ListMessagingChatsRequestObject,
) (openapi.ListMessagingChatsResponseObject, error) {
	if s.messaging == nil {
		return nil, errNoMessaging
	}

	chats, err := s.messaging.Chats(ctx, req.Integration, req.Label, min(val(req.Params.Limit), messaging.MaxPage))
	if err != nil {
		return nil, err
	}

	out := openapi.ListMessagingChats200JSONResponse{Data: make([]openapi.MessagingChat, 0, len(chats))}
	for _, c := range chats {
		out.Data = append(out.Data, openapi.MessagingChat{
			Id: c.ID, Kind: openapi.MessagingChatKind(c.Kind), Name: c.Name, LastMessageAt: c.LastMessageAt,
		})
	}

	return out, nil
}

// ListMessagingMessages lists the messages kept of a messaging account, the latest first.
func (s *Server) ListMessagingMessages(ctx context.Context, req openapi.ListMessagingMessagesRequestObject,
) (openapi.ListMessagingMessagesResponseObject, error) {
	if s.messaging == nil {
		return nil, errNoMessaging
	}

	q := messaging.Query{
		Chat: val(req.Params.Chat), ID: val(req.Params.Id), Search: val(req.Params.Q), Limit: val(req.Params.Limit),
	}
	if req.Params.Before != nil {
		q.Before = *req.Params.Before
	}

	msgs, err := s.messaging.Messages(ctx, req.Integration, req.Label, q)
	if err != nil {
		return nil, err
	}

	out := openapi.ListMessagingMessages200JSONResponse{Data: make([]openapi.MessagingMessage, 0, len(msgs))}
	for _, m := range msgs {
		msg := openapi.MessagingMessage{
			Id: m.ID, Chat: m.Chat, ChatName: m.ChatName, Sender: m.Sender, SenderName: m.SenderName, At: m.At,
			FromMe: m.FromMe, Text: m.Text, QuotedId: opt(m.QuotedID), Caption: opt(m.Caption),
			FileName: opt(m.FileName), MimeType: opt(m.MimeType), Edited: m.Edited, Revoked: m.Revoked,
			MediaKept: m.MediaKept,
		}
		if m.MediaType != "" {
			kind := openapi.MessagingMessageMediaType(m.MediaType)
			msg.MediaType = &kind
		}

		out.Data = append(out.Data, msg)
	}

	return out, nil
}

// ReadMessagingMedia answers a kept message's image or file (issue #634), downloaded first when it is not kept yet.
// It is sent as an opaque download, as an Artifact's file is: never served as a page.
func (s *Server) ReadMessagingMedia(ctx context.Context, req openapi.ReadMessagingMediaRequestObject,
) (openapi.ReadMessagingMediaResponseObject, error) {
	if s.messaging == nil {
		return nil, errNoMessaging
	}

	media, err := s.messaging.Media(ctx, req.Integration, req.Label, req.Chat, req.Message)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(media.Path)
	if err != nil {
		return nil, fmt.Errorf("reading the kept file: %w", err)
	}

	name := media.FileName
	if name == "" {
		name = filepath.Base(media.Path)
	}

	return download{name: name, data: data}, nil
}

func (d download) VisitReadMessagingMediaResponse(w http.ResponseWriter) error { return d.write(w) }

// SyncMessagingFromPhone asks the owner's phone for the past of every chat (issue #697).
func (s *Server) SyncMessagingFromPhone(ctx context.Context, req openapi.SyncMessagingFromPhoneRequestObject,
) (openapi.SyncMessagingFromPhoneResponseObject, error) {
	if s.messaging == nil {
		return nil, errNoMessaging
	}

	if err := s.messaging.SyncFromPhone(ctx, req.Integration, req.Label); err != nil {
		return nil, err
	}

	return openapi.SyncMessagingFromPhone202Response{}, nil
}

// BackfillMessagingChat asks the phone for older messages of a chat (issue #634).
func (s *Server) BackfillMessagingChat(ctx context.Context, req openapi.BackfillMessagingChatRequestObject,
) (openapi.BackfillMessagingChatResponseObject, error) {
	if s.messaging == nil {
		return nil, errNoMessaging
	}

	count := 0
	if req.Body != nil {
		count = val(req.Body.Count)
	}

	got, err := s.messaging.Backfill(ctx, req.Integration, req.Label, req.Chat, count)
	if err != nil {
		return nil, err
	}

	return openapi.BackfillMessagingChat200JSONResponse{Added: got.Added, Complete: got.Complete}, nil
}
