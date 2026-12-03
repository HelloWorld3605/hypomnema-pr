// Package mcpclient is the control plane's client of a remote MCP server, an Integration of kind mcp (issue #1772,
// decisions 7, 8, 11, 12 and 15). It speaks MCP 2026-07-28 over streamable HTTP through the official Go SDK
// (github.com/modelcontextprotocol/go-sdk): server/discover first, with the Mcp-Method and Mcp-Name headers, the
// _meta envelope and no session, and the 2025-11-25 initialize when the server answers only that revision, as the SDK
// does by itself (mcp/client.go:309-417, Client.Connect). Coder's chat loop is such a client
// (coderd/x/chatd/mcpclient/mcpclient.go:495-600): a connect bounded with the tool listing in one budget, a call
// bounded by its own, and an HTTP client whose every dial goes through safedial.
//
// Nothing deprecated in 2026-07-28 is offered (owner, 2026-12-03): no HTTP+SSE, no stdio, and no Roots, Sampling or
// Logging. A server's request for input (MRTR, resultType input_required) is not answered here: a call returns it as
// InputRequired, for the owner's approvals to answer (#1772, PR 2).
package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/safedial"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// DefaultConnectTimeout bounds a connect and its tool listing, together, as Coder's connectTimeout
	// (coderd/x/chatd/mcpclient/mcpclient.go:61-65): one slow server cannot hold up the rest.
	DefaultConnectTimeout = 10 * time.Second
	// DefaultCallTimeout bounds one tool call, as Coder's toolCallTimeout (mcpclient.go:67-69).
	DefaultCallTimeout = 60 * time.Second
	// MaxTimeout is the longest a call may be given: Omnigent's limit for a service (1-300 s).
	MaxTimeout = 5 * time.Minute
	// MaxConnectTimeout is the longest a connect may be given: a server is checked as it is added, within the
	// request that adds it, which the control plane's HTTP server ends after 30 s (platform.Serve, WriteTimeout).
	MaxConnectTimeout = 20 * time.Second
	// maxTools bounds the tools read of one server, across its pages.
	maxTools = 1000
)

// Errors a connect or a call wraps.
var (
	// ErrSignInRequired: the server refused the request for its credential (HTTP 401 or 403); the owner signs in, or
	// gives it other headers.
	ErrSignInRequired = errors.New("the server asks for a sign-in")
	// ErrInvalid: a server's address or settings are not ones the client speaks to.
	ErrInvalid = errors.New("invalid MCP server")
)

// Server is one remote MCP server, as the owner set it up.
type Server struct {
	// URL is its streamable HTTP endpoint, https only.
	URL string
	// Headers are sent with every request: an API key, a bearer token. Their values are secrets.
	Headers map[string]string
	// ConnectTimeout and CallTimeout are the server's own; zero is the default.
	ConnectTimeout time.Duration
	CallTimeout    time.Duration
}

func (s Server) connectTimeout() time.Duration {
	if s.ConnectTimeout > 0 {
		return s.ConnectTimeout
	}

	return DefaultConnectTimeout
}

func (s Server) callTimeout() time.Duration {
	if s.CallTimeout > 0 {
		return s.CallTimeout
	}

	return DefaultCallTimeout
}

// CheckURL is the address of a server as the client speaks to it: https, with a host and no user in it. Localhost,
// private and link-local hosts are refused when they are dialed, by name or by address, and after each redirect.
func CheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("%w: an MCP server is an https:// address with a host, such as "+
			"https://mcp.context7.com/mcp", ErrInvalid)
	}

	return u, nil
}

// CheckTimeout is a call's timeout the owner gave: zero for the default, else between one second and MaxTimeout.
func CheckTimeout(d time.Duration) error {
	if d != 0 && (d < time.Second || d > MaxTimeout) {
		return fmt.Errorf("%w: a call's timeout is between 1s and %s", ErrInvalid, MaxTimeout)
	}

	return nil
}

// CheckConnectTimeout is a connect's timeout the owner gave: zero for the default, else between one second and
// MaxConnectTimeout.
func CheckConnectTimeout(d time.Duration) error {
	if d != 0 && (d < time.Second || d > MaxConnectTimeout) {
		return fmt.Errorf("%w: a connect's timeout is between 1s and %s", ErrInvalid, MaxConnectTimeout)
	}

	return nil
}

// Client connects to remote MCP servers.
type Client struct {
	http *http.Client
	impl *mcp.Implementation
}

// New is a client whose every connection goes through safedial (Coder's NewHTTPClient,
// coderd/x/chatd/mcpclient/mcphttpclient.go:30-52): loopback, private, link-local and the other special-use
// addresses are refused at the dialer, after resolving a name and on each redirect, so no request reaches them.
// Redirects stay on their origin, as Coder's clients with headers (mcphttpclient.go, httpClientWithHeaders). opts
// are safedial's, and base the transport whose settings it keeps (TLS); nil is net/http's default. A test trusts its
// own server's certificate with base and allows its loopback address with safedial.WithAllowedPrefixes.
func New(version string, base *http.Transport, opts ...safedial.Option) *Client {
	opts = append([]safedial.Option{safedial.WithRedirectPolicy(safedial.RedirectSameOrigin)}, opts...)
	// Not safedial's nil default: its whole-client timeout would cut a stream that answers a call (Coder,
	// mcphttpclient.go:40-44). Each connect and call has its own deadline instead.
	httpClient := &http.Client{}
	if base != nil {
		httpClient.Transport = base
	}

	guarded := safedial.NewHTTPClient(httpClient, opts...)

	return &Client{http: guarded, impl: &mcp.Implementation{Name: "hypomnema", Version: version}}
}

// Session is a connection to one server. A 2026-07-28 server keeps nothing between requests; a 2025-11-25 one
// keeps a session, which Close ends.
type Session struct {
	cs        *mcp.ClientSession
	server    Server
	auth      *authWatch
	transport *http.Transport
}

// Connect speaks to a server: server/discover, or initialize when it answers only 2025-11-25. It is bounded by
// the server's connect timeout. ErrSignInRequired when the server refused the credential.
func (c *Client) Connect(ctx context.Context, srv Server) (*Session, error) {
	if _, err := CheckURL(srv.URL); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, srv.connectTimeout())
	defer cancel()

	got := await(ctx, func() connected {
		s, err := c.connect(ctx, srv)

		return connected{session: s, err: err}
	})

	return got.session, got.err
}

// connected is what a connect, and a listing after it, gave.
type connected struct {
	session  *Session
	protocol string
	tools    []*mcp.Tool
	err      error
}

// await runs a connect and gives up on it when ctx ends, as Coder's awaitConnect (mcpclient.go:625-649): the SDK's
// streamable transport detaches its requests from the context once they started, so a server that never answers
// would hold the connect past its timeout. A session that comes after is closed.
func await(ctx context.Context, connect func() connected) connected {
	done := make(chan connected, 1)

	go func() { done <- connect() }()

	select {
	case got := <-done:
		return got
	case <-ctx.Done():
		go func() {
			if late := <-done; late.session != nil {
				_ = late.session.Close()
			}
		}()

		return connected{err: fmt.Errorf("connecting: %w", ctx.Err())}
	}
}

func (c *Client) connect(ctx context.Context, srv Server) (*Session, error) {
	guarded, ok := c.http.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("connecting: the client's transport is not net/http's")
	}

	// A request the SDK detached still ends: its answer's headers must come within the server's longest timeout,
	// as Coder bounds them by its call timeout (mcphttpclient.go:19-28). A clone keeps safedial's dialer.
	transport := guarded.Clone()
	transport.ResponseHeaderTimeout = max(srv.connectTimeout(), srv.callTimeout())

	auth := &authWatch{base: transport, headers: maps.Clone(srv.Headers)}
	httpClient := *c.http
	httpClient.Transport = auth

	client := mcp.NewClient(c.impl, &mcp.ClientOptions{
		// No roots: the SDK's default declares them, which 2026-07-28 deprecates (SEP-2577).
		Capabilities: &mcp.ClientCapabilities{},
		// A server's request for input is returned to the caller, not answered by handlers (go-sdk
		// mcp/mrtr.go:20-30).
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})

	mcpTransport := &mcp.StreamableClientTransport{
		Endpoint: srv.URL, HTTPClient: &httpClient,
		// The standalone GET is a 2025-11-25 server's channel for its own requests and notices, which nothing here
		// reads yet; Coder's agent turns it off too, since the SDK opens it on a context the connect timeout does
		// not end (agent/x/agentmcp/manager.go:940-950).
		DisableStandaloneSSE: true,
	}

	cs, err := client.Connect(ctx, mcpTransport, nil)
	if err != nil {
		transport.CloseIdleConnections()

		return nil, auth.explain("connecting", err)
	}

	return &Session{cs: cs, server: srv, auth: auth, transport: transport}, nil
}

// Protocol is the revision the server speaks: 2026-07-28, or 2025-11-25 and older.
func (s *Session) Protocol() string {
	if r := s.cs.InitializeResult(); r != nil {
		return r.ProtocolVersion
	}

	return ""
}

// ServerName is the name the server gave for itself, when it gave one.
func (s *Session) ServerName() string {
	if r := s.cs.InitializeResult(); r != nil && r.ServerInfo != nil {
		return r.ServerInfo.Name
	}

	return ""
}

// Close ends the session and its connections.
func (s *Session) Close() error {
	err := s.cs.Close()
	s.transport.CloseIdleConnections()

	return err
}

// Tools reads the server's tools, every page, bounded by ctx.
func (s *Session) Tools(ctx context.Context) ([]*mcp.Tool, error) {
	var out []*mcp.Tool

	for tool, err := range s.cs.Tools(ctx, nil) {
		if err != nil {
			return nil, s.auth.explain("listing the tools", err)
		}

		if tool == nil {
			return nil, errors.New("listing the tools: the server listed a tool that is null")
		}

		if len(out) == maxTools {
			return nil, fmt.Errorf("listing the tools: the server lists more than %d", maxTools)
		}

		out = append(out, tool)
	}

	return out, nil
}

// Call is one tools/call. Answers and State continue a call the server asked input for (MRTR): the answers to its
// InputRequired, by its ids, and the state it gave back.
type Call struct {
	Tool      string
	Arguments json.RawMessage
	Answers   mcp.InputResponseMap
	State     string
}

// Result is what a call gave: the tool's result, or the input the server asks for before it runs.
type Result struct {
	// Tool is the tool's result; nil when the server asks for input.
	Tool *mcp.CallToolResult
	// Input is what the server asks for (resultType input_required); nil when the tool ran.
	Input *InputRequired
}

// InputRequired is a server's request for input before a call can go on (SEP-2322, MRTR): what it asks, by the
// ids the answers go back under, and the state the next round sends back unchanged.
type InputRequired struct {
	Requests map[string]InputRequest
	State    string
}

// Kinds of InputRequest.
const (
	InputElicit  = "elicit"
	InputSample  = "sample"
	InputRoots   = "roots"
	InputUnknown = "unknown"
)

// InputRequest is one thing a server asks for. Only an elicitation can be answered: Sampling and Roots are
// deprecated in 2026-07-28 and offered by no client of Hypomnema's.
type InputRequest struct {
	// Kind is InputElicit, InputSample, InputRoots or InputUnknown.
	Kind string
	// Message is what an elicitation asks the owner, Mode is form or url, and URL the page a url one opens.
	Message string
	Mode    string
	URL     string
	// Schema is what a form elicitation asks to be answered with.
	Schema any
}

// Call runs one tool, bounded by the server's call timeout.
func (s *Session) Call(ctx context.Context, call Call) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, s.server.callTimeout())
	defer cancel()

	params := &mcp.CallToolParams{
		Name: call.Tool, InputResponses: call.Answers, RequestState: call.State,
	}
	if len(call.Arguments) > 0 {
		params.Arguments = call.Arguments
	}

	res, err := s.cs.CallTool(ctx, params)
	if err != nil {
		return Result{}, s.auth.explain("calling "+call.Tool, err)
	}

	if res.NeedsInput() || len(res.InputRequests) > 0 || res.RequestState != "" {
		return Result{Input: inputOf(res)}, nil
	}

	return Result{Tool: res}, nil
}

func inputOf(res *mcp.CallToolResult) *InputRequired {
	out := &InputRequired{Requests: make(map[string]InputRequest, len(res.InputRequests)), State: res.RequestState}

	for id, r := range res.InputRequests {
		switch p := r.(type) {
		case *mcp.ElicitParams:
			out.Requests[id] = InputRequest{
				Kind: InputElicit, Message: p.Message, Mode: p.Mode, URL: p.URL, Schema: p.RequestedSchema,
			}
		//nolint:staticcheck // Deprecated in 2026-07-28 (SEP-2577); named only to say what a server asked for.
		case *mcp.CreateMessageParams, *mcp.CreateMessageWithToolsParams:
			out.Requests[id] = InputRequest{Kind: InputSample}
		//nolint:staticcheck // As above.
		case *mcp.ListRootsParams:
			out.Requests[id] = InputRequest{Kind: InputRoots}
		default:
			out.Requests[id] = InputRequest{Kind: InputUnknown}
		}
	}

	return out
}

// The status of a server (decision 11), as Onyx's lifecycle and Coder's connect outcomes
// (mcpclient.go:76-93) say it.
const (
	StateConnected     = "connected"
	StateNeedsSignIn   = "needs_sign_in"
	StateFetchingTools = "fetching_tools"
	StateError         = "error"
)

// Status is how a server answered its last check.
type Status struct {
	// State is StateConnected, StateNeedsSignIn, StateFetchingTools or StateError.
	State string
	// Reason says why, for StateNeedsSignIn and StateError.
	Reason string
	// Protocol is the revision it spoke, and Tools what it listed, when connected.
	Protocol string
	Tools    []*mcp.Tool
	// ToolNames are the tools' names as they may be shown: without a value of the headers sent.
	ToolNames []string
}

// Check connects to a server and lists its tools, in one connect timeout as Coder's connectOne
// (mcpclient.go:555-575), and says how it went.
func (c *Client) Check(ctx context.Context, srv Server) Status {
	if _, err := CheckURL(srv.URL); err != nil {
		return Status{State: StateError, Reason: err.Error()}
	}

	ctx, cancel := context.WithTimeout(ctx, srv.connectTimeout())
	defer cancel()

	got := await(ctx, func() connected {
		s, err := c.connect(ctx, srv)
		if err != nil {
			return connected{err: err}
		}
		defer s.Close() //nolint:errcheck // The tools were read or failed; ending the session adds nothing.

		tools, err := s.Tools(ctx)
		if err != nil {
			return connected{err: err}
		}

		return connected{tools: tools, protocol: s.Protocol()}
	})
	if got.err != nil {
		return failed(ctx, got.err)
	}

	r := newRedactor(srv.Headers)
	names := make([]string, 0, len(got.tools))

	for _, t := range got.tools {
		names = append(names, r.text(t.Name))
	}

	return Status{State: StateConnected, Protocol: got.protocol, Tools: got.tools, ToolNames: names}
}

// failed is the status of a check that failed. Its reason holds no value of the headers sent: what the server said
// is hidden once and cut, where it enters (authWatch.explain), and the rest is the client's own words; hidden again,
// a placeholder would be garbled by a value it holds a letter of (issue #1796).
func failed(ctx context.Context, err error) Status {
	if errors.Is(err, ErrSignInRequired) {
		return Status{State: StateNeedsSignIn, Reason: err.Error()}
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Status{State: StateError, Reason: "the server did not answer within its connect timeout"}
	}

	return Status{State: StateError, Reason: err.Error()}
}

// authWatch sends a server's headers with each request and notes when the server refused its credential: the SDK
// says only "Unauthorized" (go-sdk mcp/streamable.go:2845-2847, checkResponse), not which status it was.
type authWatch struct {
	base    http.RoundTripper
	headers map[string]string
	refused atomic.Bool
}

func (a *authWatch) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(a.headers) > 0 {
		req = req.Clone(req.Context())
		for k, v := range a.headers {
			req.Header.Set(k, v)
		}
	}

	resp, err := a.base.RoundTrip(req)
	if err == nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		a.refused.Store(true)
	}

	return resp, err
}

// explain wraps an error of the SDK's: ErrSignInRequired when the server refused the credential. Its text holds no
// value of the headers sent (redact.go): the SDK repeats a server's own error message, which may echo them.
func (a *authWatch) explain(doing string, err error) error {
	if a.refused.Load() {
		return fmt.Errorf("%s: %w", doing, ErrSignInRequired)
	}

	wrapped := fmt.Errorf("%s: %w", doing, err)

	return &redactedError{text: newRedactor(a.headers).text(wrapped.Error()), err: wrapped}
}
