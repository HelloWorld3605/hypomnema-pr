package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// A remote MCP server's tools, for the agents given its Connection (issue #1772, decisions 2, 3, 9 and 10). The
// control plane is the client: it lists a server's tools and calls them with the credential the vault keeps, so no
// agent or node ever holds it, as Coder's chat loop, Onyx's MCP tool and Omnigent's gateway call a server from their
// own server (coderd/x/chatd/mcpclient/mcpclient.go, onyx mcp_tool.py, omnigent mcp_gateway.py). Each server keeps
// one session open, which hears when its tools change; its tools are kept for the server's ttlMs, or, in a revision
// without one, until the server says they changed, and are read again after (SEP-2549; OpenClaw, Hermes, Codex and
// Gemini CLI list again on the notice).

const (
	// mcpToolSep joins a server's label and its tool's name in the name an agent calls: <label>__<tool>, as
	// Omnigent's gateway names a service's tools and Coder's chat loop a server's (toolNameSep).
	mcpToolSep = "__"
	// maxMCPToolName is the longest name an agent is given, the strictest model API's (OpenAI's 64), as Coder caps
	// it (aibridge/mcp/tool.go, MaxToolNameLen).
	maxMCPToolName = 64
	// maxMCPToolFilter bounds the names of an include or an exclude list.
	maxMCPToolFilter = 1000
	// maxMCPToolNameLen is the longest name of a tool an include or exclude list names (MCP's, SEP-986).
	maxMCPToolNameLen = 128
	// mcpRetryBase is how long a failed listing waits before trying a server again, doubling on each failure up to
	// mcpRetryMax, so a hanging server does not stall every listing.
	mcpRetryBase = 5 * time.Second
	mcpRetryMax  = 5 * time.Minute
)

// notToolNameChar is what a model API refuses in a tool's name: Coder replaces it with _ (aibridge/mcp/tool.go,
// SanitizeToolName).
var notToolNameChar = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// MCPTool is one tool of a remote MCP server as agents are given it.
type MCPTool struct {
	// Name is what an agent calls it: <label>__<tool>.
	Name string
	// Tool is its action ID and, for a native tool, the name it is called by on the server.
	Tool string
	// Operation is set when the tool calls a resource or prompt method.
	Operation   mcpclient.ContentOperation
	Title       string
	Description string
	InputSchema json.RawMessage
	// App is the ui:// address of the page the tool declares (MCP Apps, issue #1772 decision 19), empty for none.
	App string
	// Visibility is whom the tool is for: the model, the app, or both (mcpclient.ToolApp).
	Visibility []string
}

// ForModel says whether an agent is given the tool: one whose visibility leaves out the model is the app's only
// (apps.mdx "Visibility": the host MUST NOT list it to the agent).
func (t MCPTool) ForModel() bool { return slices.Contains(t.Visibility, mcpclient.VisibleToModel) }

// ForApp says whether an app may call the tool: a native tool whose visibility names the app (apps.mdx
// "Visibility": the host MUST reject an app's call of any other). The resource and prompt tools are Hypomnema's,
// not the server's, and no app calls them.
func (t MCPTool) ForApp() bool {
	return t.Operation == "" && slices.Contains(t.Visibility, mcpclient.VisibleToApp)
}

// mcpLive is what is kept of a server the agents use: its session, which hears when its tools change, and its tools
// as last listed.
type mcpLive struct {
	// mu guards the fields below; it is never held across network I/O (Watch, List, Call).
	mu sync.Mutex
	// closed is set by forgetLive so an in-flight connect closes its session instead of keeping it.
	closed bool
	// key says which address, headers and timeouts the session was opened with: another opens another.
	key     string
	session *mcpclient.Session
	// ended is closed when session ends.
	ended    chan struct{}
	listing  mcpclient.Listing
	listedAt time.Time
	listed   bool
	// refreshing is non-nil while one goroutine is refreshing this server's list, and closed when it finishes.
	refreshing chan struct{}
	// failures counts consecutive listing failures; retryAfter is when the next refresh may run.
	failures   int
	retryAfter time.Time
	lastErr    error
	// changed says the server said its tools changed since they were last listed.
	changed atomic.Bool
}

// liveOf is what is kept of a server, by its label.
func (s *Service) liveOf(label string) *mcpLive {
	s.mcpLiveMu.Lock()
	defer s.mcpLiveMu.Unlock()

	l, ok := s.mcpLive[label]
	if !ok {
		l = &mcpLive{}
		s.mcpLive[label] = l
	}

	return l
}

// forgetLive closes a removed server's session.
func (s *Service) forgetLive(label string) {
	s.mcpLiveMu.Lock()
	l, ok := s.mcpLive[label]
	delete(s.mcpLive, label)
	s.mcpLiveMu.Unlock()

	if ok {
		l.mu.Lock()
		l.closed = true
		old := l.detach()
		l.mu.Unlock()

		if old != nil {
			_ = old.Close()
		}
	}
}

// CloseMCP closes the session of every server agents used: the control plane stops.
func (s *Service) CloseMCP() {
	s.mcpLiveMu.Lock()
	labels := make([]string, 0, len(s.mcpLive))
	for label := range s.mcpLive {
		labels = append(labels, label)
	}
	s.mcpLiveMu.Unlock()

	for _, label := range labels {
		s.forgetLive(label)
	}
}

// listAgain makes a server's tools be read again at the next listing: the owner's "Check again".
func (s *Service) listAgain(label string) {
	l := s.liveOf(label)
	l.changed.Store(true)

	l.mu.Lock()
	l.failures, l.retryAfter, l.lastErr = 0, time.Time{}, nil
	l.mu.Unlock()
}

// keyOf names the address, headers, timeouts and OAuth grant a session is opened with, without keeping a header's
// value or a token: another address, header, timeout or client opens another session.
func keyOf(srv mcpclient.Server) string {
	raw, _ := json.Marshal(srv) //nolint:errchkjson // strings, a map of strings and durations always encode
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

// detach clears the session and forgets the tools, returning any session to close outside l.mu; l.mu is held.
func (l *mcpLive) detach() *mcpclient.Session {
	old := l.session
	l.session, l.listed, l.key = nil, false, ""

	return old
}

// open is the server's session, opened when there is none or when it was opened with another address, headers,
// timeouts or OAuth grant. It never holds l.mu across network I/O.
func (l *mcpLive) open(ctx context.Context, client *mcpclient.Client, srv mcpclient.Server) (*mcpclient.Session,
	error,
) {
	key := keyOf(srv)

	var old *mcpclient.Session

	l.mu.Lock()
	if key != l.key {
		old = l.detach()
		l.key = key
		l.failures, l.retryAfter, l.lastErr = 0, time.Time{}, nil
	}

	if l.session != nil && !isClosed(l.ended) {
		session := l.session
		l.mu.Unlock()

		return session, nil
	}
	l.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	session, err := client.Watch(ctx, srv, func() { l.changed.Store(true) })
	if err != nil {
		return nil, err
	}

	ended := make(chan struct{})

	l.mu.Lock()
	if l.closed || l.key != key {
		l.mu.Unlock()
		_ = session.Close()

		return nil, errors.New("MCP server session was replaced while connecting")
	}

	if l.session != nil && !isClosed(l.ended) {
		existing := l.session
		l.mu.Unlock()
		_ = session.Close()

		return existing, nil
	}

	l.session, l.ended = session, ended
	l.mu.Unlock()

	// A session that ends hears no more notices: the tools kept until a notice are read again, in a new session.
	go func() {
		session.Wait()
		close(ended)
	}()

	return session, nil
}

// isClosed says whether c is closed.
func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// fresh says the tools listed may still be given: within the server's ttlMs, or until it says they changed.
func (l *mcpLive) fresh(now time.Time) bool {
	if !l.listed || l.session == nil || isClosed(l.ended) || l.changed.Load() {
		return false
	}

	return l.listing.UntilChanged || now.Before(l.listedAt.Add(l.listing.TTL))
}

// mcpRetryDelay is the exponential backoff after n consecutive listing failures, capped at mcpRetryMax.
func mcpRetryDelay(failures int) time.Duration {
	delay := mcpRetryBase
	for i := 1; i < failures && delay < mcpRetryMax; i++ {
		delay *= 2
	}

	return min(delay, mcpRetryMax)
}

// tools are the server's tools, as kept while they are fresh, else read again. A server that cannot be read again
// keeps the tools and capabilities it last listed and backs off before trying again; while one refresh runs,
// concurrent callers get the cached list instead of queueing on a hanging server.
func (l *mcpLive) tools(ctx context.Context, client *mcpclient.Client, srv mcpclient.Server, nowFn func() time.Time,
) (mcpclient.Listing, error) {
	key := keyOf(srv)

	for {
		now := nowFn()

		l.mu.Lock()
		if key != l.key {
			old := l.detach()
			l.key = key
			l.failures, l.retryAfter, l.lastErr = 0, time.Time{}, nil
			if old != nil {
				l.mu.Unlock()
				_ = old.Close()
				continue
			}
		}

		if l.fresh(now) {
			listing := l.listing
			l.mu.Unlock()

			return listing, nil
		}

		if !l.retryAfter.IsZero() && now.Before(l.retryAfter) {
			if l.listed {
				listing := l.listing
				l.mu.Unlock()

				return listing, nil
			}

			lastErr := l.lastErr
			l.mu.Unlock()

			return mcpclient.Listing{}, lastErr
		}

		if wait := l.refreshing; wait != nil {
			if l.listed {
				cached := l.listing
				l.mu.Unlock()

				return cached, nil
			}
			l.mu.Unlock()

			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return mcpclient.Listing{}, ctx.Err()
			}
		}

		done := make(chan struct{})
		l.refreshing = done
		l.mu.Unlock()

		return l.refresh(ctx, client, srv, key, nowFn, done)
	}
}

// refresh opens or reuses the server's session and lists its tools without holding l.mu across network I/O.
func (l *mcpLive) refresh(ctx context.Context, client *mcpclient.Client, srv mcpclient.Server, key string,
	nowFn func() time.Time, done chan struct{},
) (mcpclient.Listing, error) {
	defer func() {
		l.mu.Lock()
		if l.refreshing == done {
			l.refreshing = nil
		}
		l.mu.Unlock()
		close(done)
	}()

	session, err := l.open(ctx, client, srv)
	if err == nil {
		// Before the listing: a notice that comes while it runs is for a list it may not hold.
		l.changed.Store(false)

		var listing mcpclient.Listing
		if listing, err = session.List(ctx); err == nil {
			now := nowFn()

			l.mu.Lock()
			if !l.closed && l.key == key {
				l.listing, l.listedAt, l.listed = listing, now, true
				l.failures, l.retryAfter, l.lastErr = 0, time.Time{}, nil
			}
			l.mu.Unlock()

			return listing, nil
		}

		// A session that failed is opened again next time.
		var toClose *mcpclient.Session

		l.mu.Lock()
		if l.session == session {
			toClose = session
			l.session = nil
		}
		l.mu.Unlock()

		if toClose != nil {
			_ = toClose.Close()
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.closed && l.key == key && !errors.Is(ctx.Err(), context.Canceled) {
		l.failures++
		l.lastErr = err
		l.retryAfter = nowFn().Add(mcpRetryDelay(l.failures))
	}

	if l.listed && l.key == key {
		return l.listing, nil
	}

	return mcpclient.Listing{}, err
}

// mcpConnection is a server's Connection and the server as the client speaks to it.
func (s *Service) mcpConnection(ctx context.Context, label string) (orchestration.Connection, mcpclient.Server,
	error,
) {
	if s.mcp == nil {
		return orchestration.Connection{}, mcpclient.Server{}, fmt.Errorf("%w: this control plane speaks to no MCP "+
			"server", orchestration.ErrUnavailable)
	}

	conn, err := s.store.ConnectionOf(ctx, MCPID, label)
	if err != nil {
		return orchestration.Connection{}, mcpclient.Server{}, err
	}

	srv, err := s.mcpServer(ctx, conn)
	if err != nil {
		return orchestration.Connection{}, mcpclient.Server{}, err
	}

	return conn, srv, nil
}

// MCPTools are the tools of the server mcp:<label> agents are given: those its include list names, when it has one,
// less those its exclude list names, as Coder's aibridge filters a server's tools (aibridge/mcp, FilterAllowedTools:
// the deny list wins). A name the model APIs refuse is made one they take; of two tools whose names come out the
// same, the first is given. What the server's texts repeat of its headers is hidden.
func (s *Service) MCPTools(ctx context.Context, label string) ([]MCPTool, error) {
	conn, srv, err := s.mcpConnection(ctx, label)
	if err != nil {
		return nil, err
	}

	listing, err := s.liveOf(label).tools(ctx, s.mcp, srv, s.clock.Now)
	if err != nil {
		return nil, err
	}

	out := make([]MCPTool, 0, len(listing.Tools))
	seen := map[string]bool{}

	for _, t := range listing.Tools {
		// The original name becomes a policy action and appears in approvals and logs.
		// SEP-986 leaves # out of tool names. The service proxy uses it to identify input approvals.
		if !toolIncluded(conn, t.Name) || strings.ContainsRune(t.Name, '#') || listing.Hide(t.Name) != t.Name {
			continue
		}

		name := agentToolName(label, t.Name)
		if seen[name] {
			continue
		}

		seen[name] = true

		schema, err := listing.HideJSON(t.InputSchema)
		if err != nil || t.InputSchema == nil {
			schema = json.RawMessage(`{"type":"object"}`)
		}

		app, visibility := mcpclient.ToolApp(t)
		out = append(out, MCPTool{
			Name: name, Tool: t.Name, Title: listing.Hide(t.Title), Description: listing.Hide(t.Description),
			InputSchema: schema, App: app, Visibility: visibility,
		})
	}

	return appendContentTools(out, conn, listing), nil
}

// toolIncluded says whether a server's tool is given to agents by its include and exclude lists.
func toolIncluded(conn orchestration.Connection, tool string) bool {
	if len(conn.ToolsInclude) > 0 && !slices.Contains(conn.ToolsInclude, tool) {
		return false
	}

	return !slices.Contains(conn.ToolsExclude, tool)
}

// agentToolName is the name an agent calls a server's tool by: <label>__<tool>, in the characters the model APIs
// take, at most maxMCPToolName of them.
func agentToolName(label, tool string) string {
	name := label + mcpToolSep + notToolNameChar.ReplaceAllString(tool, "_")
	if len(name) > maxMCPToolName {
		name = name[:maxMCPToolName]
	}

	return name
}

// MCPToolLabel is the label of the server whose tool an agent's tool's name names, when it names one: the part
// before its first __, a label being lower-case letters, digits and dashes.
func MCPToolLabel(name string) (string, bool) {
	for i := 0; i+len(mcpToolSep) <= len(name); i++ {
		if name[i:i+len(mcpToolSep)] == mcpToolSep {
			label := name[:i]

			return label, orchestration.ValidConnectionLabel(label) && i+len(mcpToolSep) < len(name)
		}
	}

	return "", false
}

// CallMCP calls a tool of the server mcp:<label> by its own name, with the credential the vault keeps, within the
// server's call timeout. A call that failed short of the server's answer closes its session; the next opens another.
func (s *Service) CallMCP(ctx context.Context, label string, call mcpclient.Call) (mcpclient.Result, error) {
	conn, srv, err := s.mcpConnection(ctx, label)
	if err != nil {
		return mcpclient.Result{}, err
	}

	if call.Operation != "" && !toolIncluded(conn, mcpCapabilityID(call.Operation)) {
		return mcpclient.Result{}, errors.New("this MCP tool is no longer offered by the connection")
	}

	l := s.liveOf(label)

	session, err := l.open(ctx, s.mcp, srv)
	if err != nil {
		return mcpclient.Result{}, err
	}

	call.ConnectionLabel = label
	res, err := session.Call(ctx, call)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		var toClose *mcpclient.Session

		l.mu.Lock()
		if l.session == session {
			toClose = session
			l.session = nil
		}
		l.mu.Unlock()

		if toClose != nil {
			_ = toClose.Close()
		}
	}

	return res, err
}

// ReadMCPApp reads the page of a tool's app from the server mcp:<label>, over the session its tools are called on,
// with the same credential and within its call timeout (issue #1772, decision 19).
func (s *Service) ReadMCPApp(ctx context.Context, label, uri string) (mcpclient.App, error) {
	_, srv, err := s.mcpConnection(ctx, label)
	if err != nil {
		return mcpclient.App{}, err
	}

	session, err := s.liveOf(label).open(ctx, s.mcp, srv)
	if err != nil {
		return mcpclient.App{}, err
	}

	return session.ReadApp(ctx, uri)
}

// checkToolFilter refuses an include or exclude list that is not a list of tools' names.
func checkToolFilter(names []string) error {
	if len(names) > maxMCPToolFilter {
		return fmt.Errorf("%w: a list of tools names at most %d", ErrInvalid, maxMCPToolFilter)
	}

	seen := map[string]bool{}

	for _, name := range names {
		if name == "" || len(name) > maxMCPToolNameLen {
			return fmt.Errorf("%w: a tool's name is 1 to %d characters", ErrInvalid, maxMCPToolNameLen)
		}

		if seen[name] {
			return fmt.Errorf("%w: tool %q is named twice", ErrInvalid, name)
		}

		seen[name] = true
	}

	return nil
}
