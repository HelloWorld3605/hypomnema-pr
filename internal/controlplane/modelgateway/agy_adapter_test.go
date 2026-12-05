package modelgateway_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// agyAccount is the Antigravity account, whose token pair the gateway sends to the nodes (issue #1867).
type agyAccount struct {
	googleAccount
}

func (a *agyAccount) AgyCredentials(_ context.Context, accountID string) (nodeproto.AgyCredentials, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return nodeproto.AgyCredentials{
		AccessToken: accountID + "-access-" + strconv.Itoa(a.refreshes), RefreshToken: accountID + "-refresh",
		Expiry: time.Now().Add(time.Hour),
	}, nil
}

// agyNodes stands in for the nodes: each node's script gives the events of a turn.
type agyNodes struct {
	mu     sync.Mutex
	mode   string
	nodes  []string
	script func(node string, req nodeproto.AgyRequest) []nodeproto.AgyEvent
	// hold, when set, keeps each turn's first event until it is closed.
	hold chan struct{}

	opened   map[string]int
	requests []nodeproto.AgyRequest
	closed   int
}

func (n *agyNodes) Mode(context.Context, string) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.mode == "" {
		return modelgateway.AntigravityAgy, nil
	}

	return n.mode, nil
}

func (n *agyNodes) setMode(mode string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.mode = mode
}

func (n *agyNodes) Nodes(context.Context) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.nodes), nil
}

func (n *agyNodes) Open(_ context.Context, node string) (modelgateway.AgyStream, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.opened == nil {
		n.opened = map[string]int{}
	}

	n.opened[node]++

	return &agyStream{nodes: n, node: node}, nil
}

func (n *agyNodes) count(node string) int {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.opened[node]
}

func (n *agyNodes) lastRequest(t *testing.T) nodeproto.AgyRequest {
	t.Helper()

	n.mu.Lock()
	defer n.mu.Unlock()

	require.NotEmpty(t, n.requests)

	return n.requests[len(n.requests)-1]
}

type agyStream struct {
	nodes  *agyNodes
	node   string
	events []nodeproto.AgyEvent
	read   int
}

func (s *agyStream) Send(_ context.Context, req nodeproto.AgyRequest) error {
	s.nodes.mu.Lock()
	s.nodes.requests = append(s.nodes.requests, req)
	script := s.nodes.script
	s.nodes.mu.Unlock()

	s.events = script(s.node, req)

	return nil
}

func (s *agyStream) Next(ctx context.Context) (nodeproto.AgyEvent, error) {
	if s.read == 0 && s.nodes.hold != nil {
		select {
		case <-s.nodes.hold:
		case <-ctx.Done():
			return nodeproto.AgyEvent{}, ctx.Err()
		}
	}

	if s.read >= len(s.events) {
		return nodeproto.AgyEvent{}, io.EOF
	}

	s.read++

	return s.events[s.read-1], nil
}

func (s *agyStream) Close() {
	s.nodes.mu.Lock()
	defer s.nodes.mu.Unlock()

	s.nodes.closed++
}

func answers(events ...nodeproto.AgyEvent) func(string, nodeproto.AgyRequest) []nodeproto.AgyEvent {
	return func(string, nodeproto.AgyRequest) []nodeproto.AgyEvent { return events }
}

func failed(kind, message string) nodeproto.AgyEvent {
	return nodeproto.AgyEvent{Kind: nodeproto.AgyFailed, Error: &nodeproto.AgyError{Kind: kind, Message: message}}
}

var helloTurn = []nodeproto.AgyEvent{
	{Kind: nodeproto.AgyThinking, Text: "hmm"},
	{Kind: nodeproto.AgyText, Text: "hel"},
	{Kind: nodeproto.AgyText, Text: "lo"},
	{Kind: nodeproto.AgyDone},
}

// newAgyGateway is the Antigravity gateway with the nodes; its Cloud Code backend counts the calls that reach it,
// which the agy mode never makes.
func newAgyGateway(t *testing.T, nodes *agyNodes, subs modelgateway.Subscriptions) (chatGateway, *seen) {
	t.Helper()

	backend, got := cloudCode(t, stream(geminiEvents...))

	return newAntigravityGatewayWithConfig(t, backend, modelgateway.Config{Subscriptions: subs, Agy: nodes}), got
}

// Scenario (issue #1867): with the provider on agy, a chat is answered by agy on a node: the node is sent the
// client's chat body, the model and the account's token pair, the control plane makes no Cloud Code call, and the
// client gets OpenAI's chunks, or one completion. agy reports no tokens: the request is recorded without them.
func TestAChatIsAnsweredByAgyOnANode(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
	g, cloud := newAgyGateway(t, nodes, &agyAccount{})

	status, _, body := g.call(t, g.key, askFlash+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)

	lines := dataLines(body)
	require.Len(t, lines, 5, body)
	assert.JSONEq(t, `{"role":"assistant","reasoning_content":"hmm"}`, deltaOf(t, lines[0]))
	assert.JSONEq(t, `{"content":"hel"}`, deltaOf(t, lines[1]))
	assert.Contains(t, lines[3], `"finish_reason":"stop"`)
	assert.Equal(t, "[DONE]", lines[4])

	req := nodes.lastRequest(t)
	assert.Equal(t, nodeproto.AgyTurn, req.Kind)
	assert.Equal(t, "acc_1", req.AccountID)
	assert.Equal(t, "gemini-3.8-flash-high", req.Model)
	assert.Equal(t, "acc_1-access-0", req.Credentials.AccessToken)
	assert.Equal(t, "acc_1-refresh", req.Credentials.RefreshToken)
	assert.Contains(t, string(req.Body), `"content":"Be brief."`)
	assert.Equal(t, 0, cloud.calls(), "no v1internal call from the control plane")

	u := g.lastUsage(t)
	assert.Equal(t, "antigravity-subscription", u.Provider)
	assert.Equal(t, "acc_1", u.AccountID)
	assert.Equal(t, http.StatusOK, u.Status)
	assert.Equal(t, modelgateway.Tokens{}, u.Tokens, "agy says no tokens: the request is recorded without them")

	status, headers, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "application/json", headers.Get("Content-Type"))
	assert.Contains(t, body, `"content":"hello"`)
	assert.Contains(t, body, `"reasoning_content":"hmm"`)
	assert.Contains(t, body, `"finish_reason":"stop"`)
	assert.Equal(t, 0, cloud.calls())
}

// Review of PR #1889: agy reports no tokens, and issue #1867 records its requests without token counts. The gateway's
// estimate from the bytes is not recorded for them, nor a cost priced from it, streamed, whole or through the
// Messages translation.
func TestReviewAgyUsageWithoutTokenCounts(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	for _, ask := range []struct{ path, body string }{
		{"/v1/chat/completions", askFlash + `}`},
		{"/v1/chat/completions", askFlash + `,"stream":true}`},
		{"/v1/messages", `{"model":"flash","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		status, _, body := g.send(t, ask.path, ask.body, "Authorization", "Bearer "+g.key)
		require.Equal(t, http.StatusOK, status, body)

		u := g.lastUsage(t)
		assert.Equal(t, modelgateway.OutcomeOK, u.Outcome, ask.body)
		assert.Equal(t, modelgateway.Tokens{}, u.Tokens, ask.body)
		assert.Nil(t, u.CostMicros, ask.body)
	}
}

// Issue #1996: the tokens a turn reports are the request's tokens, streamed or whole, through chat completions and
// Messages, and its cost is priced from them; the prompt counts the cache's parts and the thought tokens are the
// reasoning.
func TestAgyTurnTokensAreRecorded(t *testing.T) {
	t.Parallel()

	turn := append(append([]nodeproto.AgyEvent{}, helloTurn[:len(helloTurn)-1]...), nodeproto.AgyEvent{
		Kind: nodeproto.AgyDone, Tokens: &nodeproto.Usage{Input: 100, Output: 20, CacheRead: 30, CacheWrite: 5, Reasoning: 8},
	})
	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(turn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	want := modelgateway.Tokens{Prompt: 135, Completion: 20, Cached: 30, CacheWrite: 5, Reasoning: 8}

	for _, ask := range []struct{ path, body string }{
		{"/v1/chat/completions", askFlash + `}`},
		{"/v1/chat/completions", askFlash + `,"stream":true}`},
		{"/v1/messages", `{"model":"flash","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/messages", `{"model":"flash","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		status, _, body := g.send(t, ask.path, ask.body, "Authorization", "Bearer "+g.key)
		require.Equal(t, http.StatusOK, status, body)

		assert.Equal(t, want, g.lastUsage(t).Tokens, "%s %s", ask.path, ask.body)
	}
}

// Issue #2106: a count agy reports as 0 is a reported 0, never replaced by the gateway's estimate from the bytes,
// streamed or whole, through chat completions and Messages; a turn that reports every count as 0 is recorded as 0.
func TestAgyTurnReportingAZeroCountIsNotEstimated(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		spent nodeproto.Usage
		want  modelgateway.Tokens
	}{
		{"no output", nodeproto.Usage{Input: 100}, modelgateway.Tokens{Prompt: 100}},
		{"no input", nodeproto.Usage{Output: 20}, modelgateway.Tokens{Completion: 20}},
		{"nothing", nodeproto.Usage{}, modelgateway.Tokens{}},
	} {
		spent := c.spent
		turn := append(append([]nodeproto.AgyEvent{}, helloTurn[:len(helloTurn)-1]...),
			nodeproto.AgyEvent{Kind: nodeproto.AgyDone, Tokens: &spent})
		nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(turn...)}
		g, _ := newAgyGateway(t, nodes, &agyAccount{})

		for _, ask := range []struct{ path, body string }{
			{"/v1/chat/completions", askFlash + `}`},
			{"/v1/chat/completions", askFlash + `,"stream":true}`},
			{"/v1/messages", `{"model":"flash","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`},
			{"/v1/messages", `{"model":"flash","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		} {
			status, _, body := g.send(t, ask.path, ask.body, "Authorization", "Bearer "+g.key)
			require.Equal(t, http.StatusOK, status, body)

			assert.Equal(t, c.want, g.lastUsage(t).Tokens, "%s: %s %s", c.name, ask.path, ask.body)
		}
	}
}

// Issue #2118: the gateway's own agy request is recorded once, as the gateway's, as before; a native agy worker's turn
// with the same tokens on the same model is a row of its own, the worker's, with the same tokens and cost, priced
// the same way. Recording the turn again adds nothing, to the rows or to the daily ledger, and the source filter
// tells the two apart.
func TestAWorkersAgyTurnIsPricedAsTheGatewaysOwn(t *testing.T) {
	t.Parallel()

	spent := nodeproto.Usage{Input: 100, Output: 20, CacheRead: 30, CacheWrite: 5, Reasoning: 8}
	turn := append(append([]nodeproto.AgyEvent{}, helloTurn[:len(helloTurn)-1]...),
		nodeproto.AgyEvent{Kind: nodeproto.AgyDone, Tokens: &spent})
	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(turn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)

	gateway := g.lastUsage(t)
	assert.Equal(t, modelgateway.UsageSourceGateway, gateway.Source)
	require.NotNil(t, gateway.CostMicros, "the gateway prices its agy request")

	worker := modelgateway.WorkerTurn{
		Turn: 1, At: time.Now().Add(-time.Minute), Duration: 30 * time.Second, Provider: "antigravity-subscription",
		UpstreamModel: "gemini-3.8-flash-high", AccountID: "acc_1", Usage: spent,
	}
	for range 2 {
		require.NoError(t, g.svc.RecordWorkerTurn(t.Context(), "dsp_1", worker))
	}

	rows, _, err := g.svc.UsageRequests(t.Context(), "24h", modelgateway.UsageRequestsFilter{}, 50, 0)
	require.NoError(t, err)
	require.Len(t, rows, 2, "the gateway's request and the worker's turn, once each")
	assert.Equal(t, gateway.ID, rows[0].ID)

	row := rows[1]
	assert.Equal(t, modelgateway.UsageSourceWorker, row.Source)
	assert.Equal(t, "antigravity-subscription/gemini-3.8-flash-high", row.Model)
	assert.Equal(t, "acc_1", row.AccountID)
	assert.Equal(t, gateway.Tokens, row.Tokens)
	assert.Equal(t, gateway.CostMicros, row.CostMicros)
	assert.Equal(t, gateway.PricedModel, row.PricedModel)

	for source, want := range map[modelgateway.UsageSource]string{
		modelgateway.UsageSourceGateway: gateway.ID, modelgateway.UsageSourceWorker: row.ID,
	} {
		only, _, err := g.svc.UsageRequests(t.Context(), "24h", modelgateway.UsageRequestsFilter{Source: source}, 50, 0)
		require.NoError(t, err)
		require.Len(t, only, 1, source)
		assert.Equal(t, want, only[0].ID, source)
	}

	for _, period := range []string{"24h", "90d"} {
		report, err := g.svc.Usage(t.Context(), period, 0)
		require.NoError(t, err)
		assert.Equal(t, int64(2), report.Totals.Requests, "%s: each counted once", period)
		assert.Equal(t, 2*(*gateway.CostMicros), report.Totals.CostMicros, period)
	}
}

// failingStreamWriter fails on the first body write to simulate a client disconnecting mid-stream.
type failingStreamWriter struct {
	header http.Header
	code   int
}

func (w *failingStreamWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}

	return w.header
}

func (w *failingStreamWriter) WriteHeader(code int) { w.code = code }

func (w *failingStreamWriter) Write([]byte) (int, error) {
	// Yield so the translator goroutine can process AgyDone concurrently with the disconnect.
	runtime.Gosched()

	return 0, errors.New("client gone")
}

// Review of PR #2001 (P1 #2): when a streaming client disconnects right as agy sends done with tokens, recording the
// usage must not race with the stream translator goroutine and must not save estimated tokens on the client_gone row.
func TestAgyStreamDisconnectDoesNotRaceOrEstimate(t *testing.T) {
	t.Parallel()

	turn := []nodeproto.AgyEvent{
		{Kind: nodeproto.AgyText, Text: "hel"},
		{
			Kind:   nodeproto.AgyDone,
			Tokens: &nodeproto.Usage{Input: 100, Output: 20, CacheRead: 30, CacheWrite: 5, Reasoning: 8},
		},
	}
	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(turn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	for _, ask := range []struct{ path, body string }{
		{"/v1/chat/completions", askFlash + `,"stream":true}`},
		{"/v1/messages", `{"model":"flash","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		for range 3 {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, ask.path, strings.NewReader(ask.body))
			req.Header.Set("Authorization", "Bearer "+g.key)
			req.Header.Set("Content-Type", "application/json")

			w := &failingStreamWriter{}
			g.mux.ServeHTTP(w, req)

			u := g.lastUsage(t)
			assert.Equal(t, modelgateway.OutcomeClientGone, u.Outcome, ask.path)
			assert.False(t, u.Tokens.Estimated, "client_gone row must never keep estimated tokens: %s %+v", ask.path, u.Tokens)
			assert.Equal(t, modelgateway.Tokens{}, u.Tokens,
				"usage chunk never reached the handler, so no tokens should be recorded: %s", ask.path)
		}
	}
}

// Scenario: agy calls one of the client's tools. The turn ends as OpenAI's tool call, streamed or whole.
func TestAToolCallOfAgyEndsTheTurnAsAToolCall(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(
		nodeproto.AgyEvent{Kind: nodeproto.AgyToolCall, ToolCall: &nodeproto.AgyToolCallPart{
			ID: "call_1", Name: "read", Arguments: `{"path":"a.txt"}`,
		}},
		nodeproto.AgyEvent{Kind: nodeproto.AgyDone},
	)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	status, _, body := g.call(t, g.key, askFlash+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)

	lines := dataLines(body)
	require.Len(t, lines, 3, body)
	assert.JSONEq(t, `{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function",`+
		`"function":{"name":"read","arguments":"{\"path\":\"a.txt\"}"}}]}`, deltaOf(t, lines[0]))
	assert.Contains(t, lines[1], `"finish_reason":"tool_calls"`)

	status, _, body = g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"tool_calls":[{"function":{"arguments":"{\"path\":\"a.txt\"}","name":"read"},`+
		`"id":"call_1","type":"function"}]`)
	assert.Contains(t, body, `"finish_reason":"tool_calls"`)
}

// Scenario: an Anthropic Messages client is answered through the gateway's translation.
func TestAMessagesClientIsAnsweredByAgy(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	status, _, body := g.send(t, "/v1/messages",
		`{"model":"flash","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`,
		"Authorization", "Bearer "+g.key)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"type":"message"`)
	assert.Contains(t, body, `"text":"hello"`)
}

// Scenario (issue #1959): two turns of one account that run together go one after the other, not at once: the
// second reaches no node until the first has ended.
func TestTwoTurnsOfOneAccountRunOneAfterTheOther(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{
		nodes: []string{"nod_a", "nod_b"}, hold: make(chan struct{}),
		script: func(node string, _ nodeproto.AgyRequest) []nodeproto.AgyEvent {
			return []nodeproto.AgyEvent{{Kind: nodeproto.AgyText, Text: "from " + node}, {Kind: nodeproto.AgyDone}}
		},
	}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
		})
	}

	opened := func() int { return nodes.count("nod_a") + nodes.count("nod_b") }

	require.Eventually(t, func() bool { return opened() == 1 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, 1, opened(), "the second turn waits for the first")

	close(nodes.hold)
	wg.Wait()

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	require.Len(t, nodes.requests, 2)
	assert.Equal(t, nodes.requests[0].AccountID, nodes.requests[1].AccountID, "the same account")
}

// Scenario: agy says the account's quota is used up, with Orca's "Resets in". The client gets a 429 with that
// wait, never a 200 carrying the notice, and the model of that account waits: the next request does not reach a
// node.
func TestAnAgyQuotaNoticeIsA429AndTheModelWaits(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(failed(nodeproto.AgyErrQuota,
		"agy: ⚠ Individual quota reached. Please upgrade your subscription to increase your limits. "+
			"Resets in 2h30m0s."))}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	status, headers, body := g.call(t, g.key, askFlash+`,"stream":true}`)
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.NotContains(t, body, "data:")
	wait, err := strconv.Atoi(headers.Get("Retry-After"))
	require.NoError(t, err)
	assert.InDelta(t, 9000, wait, 2, "the reset agy named, 2h30m")

	status, _, _ = g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Equal(t, 1, nodes.count("nod_a"), "a model that waits is not sent to a node")

	u := g.lastUsage(t)
	assert.Equal(t, http.StatusTooManyRequests, u.Status)
}

// Scenario: Google banned the account. The account is taken out of use with the ban's words, as the direct path
// does with TOS_VIOLATION; the only account resting, the client gets the gateway's own 429 (#1794).
func TestAnAgyBanTakesTheAccountOutOfUse(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(failed(nodeproto.AgyErrPolicy,
		"agy: ⚠ This service has been disabled in this account for violation of Terms of Service."))}
	account := &agyAccount{}
	g, _ := newAgyGateway(t, nodes, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.NotContains(t, body, "data:")

	until, reason := account.parked()
	assert.WithinDuration(t, time.Now().Add(24*time.Hour), until, time.Minute)
	assert.Contains(t, reason, "suspended by Google")
	assert.Equal(t, modelgateway.CoolingAuth, account.lastCode())
}

// Scenario: agy refuses the account's token. The gateway refreshes it once and sends the turn again with the fresh
// pair; refused again, the account rests for a new sign-in and, the only one, the client gets the gateway's 429.
func TestAnAgyAuthFailureRefreshesOnceThenRests(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(failed(nodeproto.AgyErrAuth,
		"agy authentication failed; the account needs a new sign-in: invalid_grant"))}
	account := &agyAccount{}
	g, _ := newAgyGateway(t, nodes, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, `"cooling_code":"auth"`)

	nodes.mu.Lock()
	require.Len(t, nodes.requests, 2, "one turn again after the refresh")
	assert.Equal(t, "acc_1-access-0", nodes.requests[0].Credentials.AccessToken)
	assert.Equal(t, "acc_1-access-1", nodes.requests[1].Credentials.AccessToken)
	nodes.mu.Unlock()

	assert.Equal(t, modelgateway.CoolingAuth, account.lastCode())
}

// Scenario: a refreshed token serves: the turn sent again answers.
func TestAnAgyAuthFailureServedAfterTheRefresh(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}}
	nodes.script = func(_ string, req nodeproto.AgyRequest) []nodeproto.AgyEvent {
		if strings.HasSuffix(req.Credentials.AccessToken, "-0") {
			return []nodeproto.AgyEvent{failed(nodeproto.AgyErrAuth, "agy: ⚠ needs sign-in")}
		}

		return helloTurn
	}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"content":"hello"`)
}

// Scenario: the model refuses the request. Nothing of the account rests and the client gets a 400.
func TestAnAgyRefusalRestsNothing(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(failed(nodeproto.AgyErrRefusal,
		"the model refused the request"))}
	account := &agyAccount{}
	g, _ := newAgyGateway(t, nodes, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusBadRequest, status, body)

	until, _ := account.parked()
	assert.True(t, until.IsZero())
}

// Scenario: a node without agy is passed over and left out for a while; the next node serves.
func TestANodeWithoutAgyIsPassedOver(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{
		nodes: []string{"nod_a", "nod_b"},
		script: func(node string, _ nodeproto.AgyRequest) []nodeproto.AgyEvent {
			if node == "nod_a" {
				return []nodeproto.AgyEvent{failed(nodeproto.AgyErrUnavailable, "this node runs no agy")}
			}

			return helloTurn
		},
	}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	for range 2 {
		status, _, body := g.call(t, g.key, askFlash+`}`)
		require.Equal(t, http.StatusOK, status, body)
	}

	assert.Equal(t, 1, nodes.count("nod_a"), "asked once, then left out")
	assert.Equal(t, 2, nodes.count("nod_b"))
}

// Scenario: no node can run agy. The client gets a 503 and nothing of the account rests: it is not at fault.
func TestNoNodeForAgyIsA503ThatRestsNothing(t *testing.T) {
	t.Parallel()

	account := &agyAccount{}
	g, cloud := newAgyGateway(t, &agyNodes{}, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.Contains(t, body, "no node can run agy")
	assert.Equal(t, 0, cloud.calls(), "never the direct path in its place")

	until, _ := account.parked()
	assert.True(t, until.IsZero())
}

// Scenario (issue #1867, agy the default mode): no node runs agy. The 503 "no node can run agy" is an overload the
// gateway moves on from: the model's next target answers, and the control plane never calls Cloud Code itself.
func TestNoNodeForAgyMovesOnToTheModelsNextTarget(t *testing.T) {
	t.Parallel()

	backend, cloud := cloudCode(t, stream(geminiEvents...))
	second, got := provider(t, plain(http.StatusOK, answer))
	g := newAntigravityGatewayWithConfig(t, backend,
		modelgateway.Config{Subscriptions: &agyAccount{}, Agy: &agyNodes{}}, second)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the next target's answer is passed on
	assert.Equal(t, 1, got.calls())
	assert.Equal(t, 0, cloud.calls(), "never the direct path in agy's place")

	u := g.lastUsage(t)
	assert.Equal(t, modelgateway.CoolingOverloaded, u.CoolingCode, "the record says why the request moved on")
}

// Scenario: the owner switches the provider back to direct. The same account, with no new sign-in, is served by the
// Cloud Code call, and no node is asked; switched to agy again, the node serves.
func TestSwitchingBetweenAgyAndDirectNeedsNoNewSignIn(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
	account := &agyAccount{}
	g, cloud := newAgyGateway(t, nodes, account)

	nodes.setMode(modelgateway.AntigravityDirect)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, cloud.calls())
	assert.Equal(t, 0, nodes.count("nod_a"))

	headers, _ := cloud.last(t)
	assert.Equal(t, "Bearer access-0", headers.Get("Authorization"), "the account's own token")

	nodes.setMode(modelgateway.AntigravityAgy)

	status, _, body = g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, cloud.calls())
	assert.Equal(t, 1, nodes.count("nod_a"))

	account.mu.Lock()
	assert.Zero(t, account.refreshes, "no new sign-in, no refresh")
	account.mu.Unlock()
}

// Scenario: the node's stream breaks after the answer began: the client's stream ends without its end mark, as for
// any provider cut short.
func TestAnAgyStreamCutShortEndsWithoutDone(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(nodeproto.AgyEvent{Kind: nodeproto.AgyText, Text: "par"})}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	status, _, body := g.call(t, g.key, askFlash+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `"content":"par"`)
	assert.NotContains(t, body, "[DONE]")

	assert.Eventually(t, func() bool {
		nodes.mu.Lock()
		defer nodes.mu.Unlock()

		return nodes.closed >= 1
	}, 2*time.Second, 10*time.Millisecond, "the node's stream is closed")
}

// slowAgyUsedUp reads the limits of its accounts slowly, as slowUsedUp does, and has agy credentials.
type slowAgyUsedUp struct {
	slowUsedUp
}

func (a *slowAgyUsedUp) AgyCredentials(ctx context.Context, accountID string) (nodeproto.AgyCredentials, error) {
	return (&agyAccount{}).AgyCredentials(ctx, accountID)
}

// Scenario (review of PR #1978): agy says the first account's quota is used up while its limits are still being
// read. The turn waiting behind it takes the account's place only once the wait is recorded, so it goes to the second
// account and no node runs the first again.
func TestAnAgyTurnWaitingBehindAQuotaRefusalGoesToTheNextAccount(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{
		nodes: []string{"nod_a"},
		script: func(_ string, req nodeproto.AgyRequest) []nodeproto.AgyEvent {
			if req.AccountID == "acc_1" {
				return []nodeproto.AgyEvent{failed(nodeproto.AgyErrQuota, "agy: ⚠ Individual quota reached.")}
			}

			return []nodeproto.AgyEvent{{Kind: nodeproto.AgyText, Text: "hi"}, {Kind: nodeproto.AgyDone}}
		},
	}
	account := &slowAgyUsedUp{slowUsedUp{
		googleAccount: googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}},
		asked:         make(chan struct{}, 4), proceed: make(chan struct{}),
	}}
	g, _ := newAgyGateway(t, nodes, account)

	var wg sync.WaitGroup

	call := func() {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
		})
	}

	call()
	<-account.asked
	call()
	waitForQueued(t, g.server, "acc_1", 1)
	close(account.proceed)
	wg.Wait()

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	first := 0

	for _, r := range nodes.requests {
		if r.AccountID == "acc_1" {
			first++
		}
	}

	assert.Equal(t, 1, first, "the waiting turn does not run on the account that is used up")
}

// agyVerifyingAccounts are Antigravity accounts that keep the mark of one Google wants verified (issue #822) and give
// agy their token pair.
type agyVerifyingAccounts struct{ *verifyingAccounts }

func (a agyVerifyingAccounts) AgyCredentials(_ context.Context, accountID string) (nodeproto.AgyCredentials, error) {
	return nodeproto.AgyCredentials{
		AccessToken: accountID + "-access-0", RefreshToken: accountID + "-refresh", Expiry: time.Now().Add(time.Hour),
	}, nil
}

// Scenario (issue #2009): a new account Google wants verified makes agy print "⚠ Verification Required"; the node
// reports it as a verification failure. The account is marked as the direct path marks one on VALIDATION_REQUIRED
// (#822), never answers 200 with the notice, and the request is served by the next account.
func TestAnAgyVerificationNoticeMarksTheAccountAndTheNextServes(t *testing.T) {
	t.Parallel()

	for _, streamed := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream=%t", streamed), func(t *testing.T) {
			t.Parallel()

			account := &verifyingAccounts{googleAccount: googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}}}
			nodes := &agyNodes{nodes: []string{"nod_a"}}
			nodes.script = func(_ string, req nodeproto.AgyRequest) []nodeproto.AgyEvent {
				if req.AccountID == "acc_1" {
					return []nodeproto.AgyEvent{failed(nodeproto.AgyErrVerification, "agy: ⚠ Verification Required")}
				}

				return helloTurn
			}
			g, _ := newAgyGateway(t, nodes, agyVerifyingAccounts{account})

			status, _, body := g.call(t, g.key, askFlash+fmt.Sprintf(`,"stream":%t}`, streamed))
			require.Equal(t, http.StatusOK, status, body)
			assert.Contains(t, body, `"finish_reason":"stop"`)
			assert.NotContains(t, body, "Verification Required")

			marks, _ := account.marked()
			assert.Len(t, marks["acc_1"], 1, "acc_1 is in the Verification state")

			nodes.mu.Lock()
			defer nodes.mu.Unlock()

			require.Len(t, nodes.requests, 2)
			assert.Equal(t, "acc_1", nodes.requests[0].AccountID)
			assert.Equal(t, "acc_2", nodes.requests[1].AccountID)
		})
	}
}

// Scenario (issue #2009): the only account needs verifying: the client gets a failure, not the notice as an answer.
func TestAnAgyVerificationNoticeOfTheOnlyAccountIsNotA200(t *testing.T) {
	t.Parallel()

	account := &verifyingAccounts{}
	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(failed(nodeproto.AgyErrVerification,
		"agy: ⚠ Verification Required"))}
	g, _ := newAgyGateway(t, nodes, agyVerifyingAccounts{account})

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.NotEqual(t, http.StatusOK, status, body)
	assert.NotContains(t, body, "Verification Required\\n")

	marks, _ := account.marked()
	assert.Len(t, marks["acc_1"], 1)
}

func testTinyPNG(t *testing.T, c color.RGBA) string {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := range 2 {
		for x := range 2 {
			img.SetRGBA(x, y, c)
		}
	}

	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))

	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// Review of PR #2069 (issue #2056, P1): through POST /v1/messages on Antigravity's agy mode, two tool_results in one
// turn where the first carries a PNG must keep the image inside the first tool's own message before the second tool's
// result, never lifted into a trailing role=user message after both results. Non-agy chat targets still receive the
// standard lifted user image on failover.
func TestReview2069MessagesToolImageOrder(t *testing.T) {
	t.Parallel()

	pngB64 := testTinyPNG(t, color.RGBA{R: 200, G: 80, A: 255})
	dataURL := "data:image/png;base64," + pngB64

	reqBody, err := json.Marshal(map[string]any{
		"model":      "flash",
		"max_tokens": 100,
		"messages": []map[string]any{
			{"role": "user", "content": "check screen and file"},
			{
				"role": "assistant",
				"content": []map[string]any{
					{"type": "tool_use", "id": "toolu_1", "name": "screenshot", "input": map[string]any{}},
					{"type": "tool_use", "id": "toolu_2", "name": "read_file", "input": map[string]any{"path": "a.txt"}},
				},
			},
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type":        "tool_result",
						"tool_use_id": "toolu_1",
						"content": []map[string]any{
							{"type": "text", "text": "captured screen"},
							{"type": "image", "source": map[string]any{
								"type": "base64", "media_type": "image/png", "data": pngB64,
							}},
						},
					},
					{
						"type":        "tool_result",
						"tool_use_id": "toolu_2",
						"content":     "second tool result",
					},
				},
			},
		},
	})
	require.NoError(t, err)

	t.Run("agy keeps image on first tool result in order", func(t *testing.T) {
		t.Parallel()

		nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
		g, _ := newAgyGateway(t, nodes, &agyAccount{})

		status, _, body := g.send(t, "/v1/messages", string(reqBody), "Authorization", "Bearer "+g.key)
		require.Equal(t, http.StatusOK, status, body)

		var sent struct {
			Messages []struct {
				Role       string          `json:"role"`
				ToolCallID string          `json:"tool_call_id"`
				Content    json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(nodes.lastRequest(t).Body, &sent))

		// Expected order: user, assistant(tool_calls), tool(toolu_1 with image), tool(toolu_2 text only).
		require.Len(t, sent.Messages, 4, "no synthetic trailing user message: %s", string(nodes.lastRequest(t).Body))
		assert.Equal(t, "tool", sent.Messages[2].Role)
		assert.Equal(t, "toolu_1", sent.Messages[2].ToolCallID)
		assert.Equal(t, "tool", sent.Messages[3].Role)
		assert.Equal(t, "toolu_2", sent.Messages[3].ToolCallID)

		var firstParts []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL struct {
				URL string `json:"url"`
			} `json:"image_url"`
		}
		require.NoError(t, json.Unmarshal(sent.Messages[2].Content, &firstParts),
			"first tool message must carry inline content blocks: %s", string(sent.Messages[2].Content))
		require.Len(t, firstParts, 2)
		assert.Equal(t, "text", firstParts[0].Type)
		assert.Equal(t, "captured screen", firstParts[0].Text)
		assert.Equal(t, "image_url", firstParts[1].Type)
		assert.Equal(t, dataURL, firstParts[1].ImageURL.URL)

		var secondText string
		require.NoError(t, json.Unmarshal(sent.Messages[3].Content, &secondText))
		assert.Equal(t, "second tool result", secondText)
	})

	t.Run("non-agy failover still lifts tool image to trailing user message", func(t *testing.T) {
		t.Parallel()

		backend, _ := cloudCode(t, stream(geminiEvents...))
		second, got := provider(t, plain(http.StatusOK, answer))
		g := newAntigravityGatewayWithConfig(t, backend,
			modelgateway.Config{Subscriptions: &agyAccount{}, Agy: &agyNodes{}}, second)

		status, _, body := g.send(t, "/v1/messages", string(reqBody), "Authorization", "Bearer "+g.key)
		require.Equal(t, http.StatusOK, status, body)

		_, forwarded := got.last(t)
		assert.Contains(t, forwarded, "[Image from tool result toolu_1]")
	})
}

// Review of PR #2069 (issue #2056, P1): on POST /v1/chat/completions to agy, two tool messages in one turn with a
// PNG on the first preserve that PNG on the first tool message in order (/v1/responses does not serve Antigravity).
func TestReview2069ChatCompletionsToolImageOrder(t *testing.T) {
	t.Parallel()

	pngB64 := testTinyPNG(t, color.RGBA{B: 220, A: 255})
	dataURL := "data:image/png;base64," + pngB64

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	reqBody, err := json.Marshal(map[string]any{
		"model": "flash",
		"messages": []map[string]any{
			{"role": "user", "content": "check screen and file"},
			{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []map[string]any{
					{
						"id": "call_1", "type": "function",
						"function": map[string]any{"name": "screenshot", "arguments": `{}`},
					},
					{
						"id": "call_2", "type": "function",
						"function": map[string]any{"name": "read_file", "arguments": `{"path":"a.txt"}`},
					},
				},
			},
			{
				"role":         "tool",
				"tool_call_id": "call_1",
				"content": []map[string]any{
					{"type": "text", "text": "captured screen"},
					{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
				},
			},
			{"role": "tool", "tool_call_id": "call_2", "content": "second tool result"},
		},
	})
	require.NoError(t, err)

	status, _, body := g.call(t, g.key, string(reqBody))
	require.Equal(t, http.StatusOK, status, body)

	var sent struct {
		Messages []struct {
			Role       string          `json:"role"`
			ToolCallID string          `json:"tool_call_id"`
			Content    json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(nodes.lastRequest(t).Body, &sent))
	require.Len(t, sent.Messages, 4)
	assert.Equal(t, "call_1", sent.Messages[2].ToolCallID)
	assert.Contains(t, string(sent.Messages[2].Content), dataURL)
	assert.Equal(t, "call_2", sent.Messages[3].ToolCallID)
}

// Review round 2 of PR #2069 (issue #2056, P1): separate text blocks inside a tool_result (e.g. "12" and "34") must
// keep the text-only path's "\n" separator when the result also carries a PNG, instead of arriving as separate parts
// that agy's ACP builder concatenates into "1234". Also probes POST /v1/chat/completions for parity with its text-only
// path.
func TestReview2069ToolTextBoundaries(t *testing.T) {
	t.Parallel()

	pngB64 := testTinyPNG(t, color.RGBA{R: 20, G: 180, B: 90, A: 255})
	dataURL := "data:image/png;base64," + pngB64

	type forwardedMsg struct {
		Role       string          `json:"role"`
		ToolCallID string          `json:"tool_call_id"`
		Content    json.RawMessage `json:"content"`
	}
	type forwardedBody struct {
		Messages []forwardedMsg `json:"messages"`
	}
	type contentPart struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}

	// agyConcatText mirrors internal/node/agy's messageParts/BuildPrompt text assembly (direct concatenation without
	// inserting a separator between consecutive text parts), so the gateway test catches glued values directly.
	agyConcatText := func(t *testing.T, raw json.RawMessage) (string, []string) {
		t.Helper()

		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s, nil
		}

		var parts []contentPart
		require.NoError(t, json.Unmarshal(raw, &parts), "content: %s", string(raw))

		var (
			sb   strings.Builder
			urls []string
		)

		for _, p := range parts {
			switch p.Type {
			case "text":
				sb.WriteString(p.Text)
			case "image_url":
				urls = append(urls, p.ImageURL.URL)
			}
		}

		return sb.String(), urls
	}

	messagesReq := func(t *testing.T, toolContent []map[string]any) string {
		t.Helper()

		raw, err := json.Marshal(map[string]any{
			"model":      "flash",
			"max_tokens": 128,
			"stream":     false,
			"messages": []map[string]any{
				{"role": "user", "content": "read both numbers"},
				{
					"role": "assistant",
					"content": []map[string]any{{
						"type": "tool_use", "id": "toolu_1", "name": "measure", "input": map[string]any{},
					}},
				},
				{
					"role": "user",
					"content": []map[string]any{{
						"type":        "tool_result",
						"tool_use_id": "toolu_1",
						"content":     toolContent,
					}},
				},
			},
		})
		require.NoError(t, err)

		return string(raw)
	}

	imgBlock := map[string]any{
		"type":   "image",
		"source": map[string]any{"type": "base64", "media_type": "image/png", "data": pngB64},
	}

	t.Run("POST /v1/messages keeps newline between tool_result text blocks with a PNG", func(t *testing.T) {
		t.Parallel()

		nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
		g, _ := newAgyGateway(t, nodes, &agyAccount{})

		// Text-only baseline: "12" and "34" arrive as "12\n34".
		textOnly := messagesReq(t, []map[string]any{
			{"type": "text", "text": "12"},
			{"type": "text", "text": "34"},
		})
		status, _, body := g.send(t, "/v1/messages", textOnly, "Authorization", "Bearer "+g.key)
		require.Equal(t, http.StatusOK, status, body)

		var baseSent forwardedBody
		require.NoError(t, json.Unmarshal(nodes.lastRequest(t).Body, &baseSent))
		require.Len(t, baseSent.Messages, 3)
		baseText, baseImgs := agyConcatText(t, baseSent.Messages[2].Content)
		require.Equal(t, "12\n34", baseText)
		require.Empty(t, baseImgs)

		cases := []struct {
			name    string
			content []map[string]any
		}{
			{
				name: "two text blocks then PNG",
				content: []map[string]any{
					{"type": "text", "text": "12"},
					{"type": "text", "text": "34"},
					imgBlock,
				},
			},
			{
				name: "PNG between two text blocks",
				content: []map[string]any{
					{"type": "text", "text": "12"},
					imgBlock,
					{"type": "text", "text": "34"},
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, _, body := g.send(t, "/v1/messages", messagesReq(t, tc.content),
					"Authorization", "Bearer "+g.key)
				require.Equal(t, http.StatusOK, status, body)

				var sent forwardedBody
				require.NoError(t, json.Unmarshal(nodes.lastRequest(t).Body, &sent))
				require.Len(t, sent.Messages, 3)
				assert.Equal(t, "tool", sent.Messages[2].Role)
				assert.Equal(t, "toolu_1", sent.Messages[2].ToolCallID)

				gotText, gotImgs := agyConcatText(t, sent.Messages[2].Content)
				assert.Equal(t, baseText, gotText,
					"tool_result text with image must match text-only path (content=%s)",
					string(sent.Messages[2].Content))
				assert.Equal(t, []string{dataURL}, gotImgs)
			})
		}
	})

	t.Run("POST /v1/chat/completions keeps tool text identical with and without a PNG", func(t *testing.T) {
		t.Parallel()

		nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
		g, _ := newAgyGateway(t, nodes, &agyAccount{})

		chatReq := func(t *testing.T, toolContent []map[string]any) string {
			t.Helper()

			raw, err := json.Marshal(map[string]any{
				"model": "flash",
				"messages": []map[string]any{
					{"role": "user", "content": "read both numbers"},
					{
						"role":    "assistant",
						"content": nil,
						"tool_calls": []map[string]any{{
							"id": "call_1", "type": "function",
							"function": map[string]any{"name": "measure", "arguments": `{}`},
						}},
					},
					{"role": "tool", "tool_call_id": "call_1", "content": toolContent},
				},
			})
			require.NoError(t, err)

			return string(raw)
		}

		status, _, body := g.call(t, g.key, chatReq(t, []map[string]any{
			{"type": "text", "text": "12"},
			{"type": "text", "text": "34"},
		}))
		require.Equal(t, http.StatusOK, status, body)

		var baseSent forwardedBody
		require.NoError(t, json.Unmarshal(nodes.lastRequest(t).Body, &baseSent))
		require.Len(t, baseSent.Messages, 3)
		baseText, baseImgs := agyConcatText(t, baseSent.Messages[2].Content)
		require.Empty(t, baseImgs)

		status, _, body = g.call(t, g.key, chatReq(t, []map[string]any{
			{"type": "text", "text": "12"},
			{"type": "text", "text": "34"},
			{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
		}))
		require.Equal(t, http.StatusOK, status, body)

		var imgSent forwardedBody
		require.NoError(t, json.Unmarshal(nodes.lastRequest(t).Body, &imgSent))
		require.Len(t, imgSent.Messages, 3)
		gotText, gotImgs := agyConcatText(t, imgSent.Messages[2].Content)
		assert.Equal(t, baseText, gotText)
		assert.Equal(t, []string{dataURL}, gotImgs)
	})
}
