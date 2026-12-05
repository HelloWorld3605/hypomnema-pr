package modelgateway_test

import (
	"context"
	"errors"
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

// Scenario (owner, 2026-12-04): one account runs on two nodes at once. Two turns of the same account that run
// together go to the two nodes, the one with fewer turns first.
func TestTwoNodesServeTheSameAccountAtOnce(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{
		nodes: []string{"nod_a", "nod_b"}, hold: make(chan struct{}),
		script: func(node string, _ nodeproto.AgyRequest) []nodeproto.AgyEvent {
			return []nodeproto.AgyEvent{{Kind: nodeproto.AgyText, Text: "from " + node}, {Kind: nodeproto.AgyDone}}
		},
	}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	bodies := make(chan string, 2)

	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
			bodies <- body
		})
	}

	// Both turns are open, one on each node, before either answers.
	require.Eventually(t, func() bool { return nodes.count("nod_a") == 1 && nodes.count("nod_b") == 1 },
		5*time.Second, 10*time.Millisecond)

	close(nodes.hold)
	wg.Wait()
	close(bodies)

	var got []string
	for b := range bodies {
		got = append(got, b)
	}

	joined := strings.Join(got, "\n")
	assert.Contains(t, joined, "from nod_a")
	assert.Contains(t, joined, "from nod_b")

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
