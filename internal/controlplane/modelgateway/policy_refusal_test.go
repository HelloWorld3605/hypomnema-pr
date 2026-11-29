package modelgateway_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// The provider's refusal for its safety policy (issue #1413), made up for the tests in the shapes Codex reads: its
// typed code cyber_policy (codex-rs/codex-api/src/api_bridge_tests.rs, map_api_error_maps_cyber_policy_from_400_body),
// and the same words with no code, as Hermes meets them (tests/agent/test_error_classifier.py).
const (
	cyberMessage = "This request has been flagged for potentially high-risk cyber activity."
	cyberError   = `{"message":"` + cyberMessage + `","type":"invalid_request","param":null,"code":"cyber_policy"}`
	cyberWords   = "This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing " +
		"your request. To get authorized for security work, join the Trusted Access for Cyber program."
)

// refusalOpening is a Codex stream refused before any output: the frames that echo the request, then the error.
var refusalOpening = []string{
	event(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress"}}`),
	event(`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_1","status":"in_progress"}}`),
	event(`{"type":"error","error":` + cyberError + `,"sequence_number":2}`),
}

// refusalOpeningUntyped is the same with the error as Codex's own tests send it, a code and a message and no type
// (codex-rs/core/tests/suite/client_websockets.rs), as a response.failed.
var refusalOpeningUntyped = []string{
	event(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress"}}`),
	event(`{"type":"response.failed","sequence_number":1,"response":{"id":"resp_1","status":"failed",` +
		`"error":{"code":"cyber_policy","message":"` + cyberMessage + `"}}}`),
}

// refusalAfterOutput is a Codex stream refused after some of the answer was sent.
var refusalAfterOutput = []string{
	event(`{"type":"response.created","response":{"id":"resp_1"}}`),
	event(`{"type":"response.output_text.delta","item_id":"msg_1","delta":"hel"}`),
	event(`{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":` + cyberError + `}}`),
}

// refusalGateway is a gateway whose model sol is served by two Codex accounts, then by another target, and whose
// Bot falls back to a model of that other target: every way a request could move on after a refusal.
func refusalGateway(t *testing.T, handle http.HandlerFunc) (chatGateway, *accounts, *seen, *seen, string) {
	t.Helper()

	backend, codexCalls := codexBackend(t, handle)
	other, otherCalls := provider(t, plain(http.StatusOK, answer))
	subs := &accounts{ids: []string{"acc_1", "acc_2"}}
	g := newCodexGatewayWithConfig(t, backend, modelgateway.Config{
		Subscriptions: subs,
		ChatFallbacks: func(context.Context, string, string) ([]string, error) { return []string{"backup"}, nil },
	}, other)

	_, err := g.svc.ApplyModel(t.Context(), "name: backup\ntargets: [{provider: p0, model: up}]\n")
	require.NoError(t, err)

	g.chat(t, "chat_bot", "")
	_, key, err := g.svc.AddChatKey(t.Context(), "chat_bot", "", "sol")
	require.NoError(t, err)

	return g, subs, codexCalls, otherCalls, key
}

// ask sends the route's request for sol, a stream.
func ask(t *testing.T, g chatGateway, key, route string) (int, string) {
	t.Helper()

	if route == "responses" {
		status, _, body := g.respond(t, key, `{"model":"sol","input":"hi"}`)

		return status, body
	}

	status, _, body := g.call(t, key, askSol+`,"stream":true}`)

	return status, body
}

// Scenario (issue #1413): the provider refuses a request for its safety policy, as an HTTP error of any status, with
// its typed code or its words alone, or inside the stream before any output. No account rests; the request goes to no
// other account, no other target and no Bot fallback; the client gets the provider's code and message unchanged, a
// stream's refusal as a 400, as Codex reads it; and the usage row records a policy refusal with its account.
func TestAPolicyRefusalRestsNothingAndMovesNowhere(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		handle http.HandlerFunc
		status int
		code   bool
		words  string
	}{
		"typed, 400":          {plain(http.StatusBadRequest, `{"error":`+cyberError+`}`), http.StatusBadRequest, true, cyberMessage},
		"typed, 403":          {plain(http.StatusForbidden, `{"error":`+cyberError+`}`), http.StatusForbidden, true, cyberMessage},
		"words only, 403":     {plain(http.StatusForbidden, `{"error":{"message":"`+cyberWords+`"}}`), http.StatusForbidden, false, cyberWords},
		"words only, 400":     {plain(http.StatusBadRequest, `{"error":{"message":"`+cyberWords+`"}}`), http.StatusBadRequest, false, cyberWords},
		"stream, first event": {stream(refusalOpening...), http.StatusBadRequest, true, cyberMessage},
		"stream, first event, no type": {
			stream(refusalOpeningUntyped...), http.StatusBadRequest, true, cyberMessage,
		},
	} {
		for _, route := range []string{"responses", "chat"} {
			t.Run(name+", "+route, func(t *testing.T) {
				t.Parallel()

				g, subs, codexCalls, otherCalls, key := refusalGateway(t, c.handle)

				status, body := ask(t, g, key, route)
				want := c.status
				if route == "responses" && strings.HasPrefix(name, "stream") {
					// The Responses route passes a refusal before output on in its stream, as the backend sent it,
					// which Codex reads as its typed error (codex-rs/codex-api/src/sse/responses.rs).
					want = http.StatusOK
				}
				assert.Equal(t, want, status, body)
				assert.Contains(t, body, c.words)
				if c.code {
					assert.Contains(t, body, `"cyber_policy"`)
				}

				assert.Equal(t, 1, codexCalls.calls(), "no other account is tried")
				assert.Zero(t, otherCalls.calls(), "no other target nor the Bot's fallback is tried")
				assert.Empty(t, subs.waited("acc_1"), "the account does not rest")
				assert.Empty(t, subs.waited("acc_2"))

				usage := g.lastUsage(t)
				assert.Equal(t, modelgateway.RefusalPolicy, usage.Refusal)
				assert.Equal(t, "acc_1", usage.AccountID)
				assert.Equal(t, "sol", usage.Model, "not the Bot's fallback")
				assert.Empty(t, usage.CoolingCode, "it did not move on")
			})
		}
	}
}

// Scenario (issue #1413): the provider refuses after some of the answer reached the client. The client gets the rest
// of the stream as the provider sent it, the refusal's code and message included; no account rests, nothing is tried
// again, and the usage row records the refusal with its account.
func TestAPolicyRefusalAfterOutputIsPassedOnAndRestsNothing(t *testing.T) {
	t.Parallel()

	for _, route := range []string{"responses", "chat"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			g, subs, codexCalls, otherCalls, key := refusalGateway(t, stream(refusalAfterOutput...))

			status, body := ask(t, g, key, route)
			assert.Equal(t, http.StatusOK, status, body)
			assert.Contains(t, body, "hel")
			assert.Contains(t, body, cyberMessage)
			if route == "responses" {
				assert.Contains(t, body, `"cyber_policy"`)
			}

			assert.Equal(t, 1, codexCalls.calls())
			assert.Zero(t, otherCalls.calls())
			assert.Empty(t, subs.waited("acc_1"))
			assert.Empty(t, subs.waited("acc_2"))

			usage := g.lastUsage(t)
			assert.Equal(t, modelgateway.RefusalPolicy, usage.Refusal)
			assert.Equal(t, "acc_1", usage.AccountID)
		})
	}
}

// Scenario (issue #1413): a rate limit, a refused sign-in and an overload are read as before, and their rows record
// no refusal; a text that mentions the code's name without being the provider's refusal is not one either.
func TestOtherRefusalsAreNoPolicyRefusal(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		handle http.HandlerFunc
		code   modelgateway.CoolingCode
	}{
		"rate limit": {plain(http.StatusTooManyRequests,
			`{"error":{"type":"rate_limit_error","message":"slow down"}}`), modelgateway.CoolingRateLimit},
		"refused sign-in": {plain(http.StatusUnauthorized,
			`{"error":{"type":"authentication_error","message":"no"}}`), modelgateway.CoolingAuth},
		"overload": {plain(http.StatusServiceUnavailable,
			`{"error":{"message":"overloaded"}}`), modelgateway.CoolingOverloaded},
		"the name in words": {plain(http.StatusForbidden,
			`{"error":{"message":"this key may not read issue 1413 about cyber_policy"}}`), modelgateway.CoolingAuth},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g, subs, _, _, key := refusalGateway(t, c.handle)

			ask(t, g, key, "responses")
			assert.Equal(t, c.code, subs.codeOf("acc_1"))
			assert.NotEmpty(t, subs.waited("acc_1"), "the account rests as before")

			for _, usage := range lastUsages(t, g) {
				assert.Empty(t, usage.Refusal)
				assert.NotContains(t, usage.Error, "policy_refusal")
			}
		})
	}
}

// lastUsages are the gateway's latest usage rows.
func lastUsages(t *testing.T, g chatGateway) []modelgateway.Usage {
	t.Helper()

	rows, err := g.svc.ListUsage(t.Context(), 10)
	require.NoError(t, err)

	return rows
}

// Scenario (issue #1413): the owner opens the Usage page after two refusals on one account and one answer. The page
// counts the refusals by account and by day, from the request rows for a short period and from the daily ledger for a
// long one, so the owner can see them repeat; nothing else follows from the count.
func TestTheUsagePageCountsRefusalsByAccountAndDay(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	g, _, _, _, key := refusalGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			plain(http.StatusBadRequest, `{"error":`+cyberError+`}`)(w, r)

			return
		}

		stream(helloEvents...)(w, r)
	})

	for range 3 {
		ask(t, g, key, "responses")
	}

	for _, period := range []string{"24h", "7d", "90d"} {
		report, err := g.svc.Usage(t.Context(), period, 0)
		require.NoError(t, err)

		require.Len(t, report.Refusals, 1, period)
		assert.Equal(t, "acc_1", report.Refusals[0].AccountID, period)
		assert.Equal(t, int64(2), report.Refusals[0].Count, period)

		now := time.Now().UTC()
		assert.Equal(t, time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC),
			report.Refusals[0].Day.UTC(), period)
		assert.Equal(t, int64(3), report.Totals.Requests, period)
	}
}

// Scenario (review round 1 of PR #1423): the backend refuses with only a code, no message, which Codex accepts
// (codex-rs/codex-api/src/sse/responses.rs, cyber_policy_error_uses_fallback_for_empty_message), inside the stream
// before any output and after some. The usage row and the day's count record the refusal from the parsed event,
// on both routes, with the account that served it.
func TestARefusalWithOnlyACodeIsCounted(t *testing.T) {
	t.Parallel()

	codeOnly := `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"cyber_policy"}}}`

	for name, frames := range map[string][]string{
		"first event": {event(`{"type":"response.created","response":{"id":"resp_1"}}`), event(codeOnly)},
		"after output": {
			event(`{"type":"response.created","response":{"id":"resp_1"}}`),
			event(`{"type":"response.output_text.delta","item_id":"msg_1","delta":"hel"}`),
			event(codeOnly),
		},
	} {
		for _, route := range []string{"responses", "chat"} {
			t.Run(name+", "+route, func(t *testing.T) {
				t.Parallel()

				g, subs, codexCalls, otherCalls, key := refusalGateway(t, stream(frames...))

				_, body := ask(t, g, key, route)
				assert.Contains(t, body, "cyber_policy", "the client gets the code")
				assert.Equal(t, 1, codexCalls.calls())
				assert.Zero(t, otherCalls.calls())
				assert.Empty(t, subs.waited("acc_1"))

				usage := g.lastUsage(t)
				assert.Equal(t, modelgateway.RefusalPolicy, usage.Refusal, usage.Error)
				assert.Equal(t, "acc_1", usage.AccountID)

				report, err := g.svc.Usage(t.Context(), "90d", 0)
				require.NoError(t, err)
				require.Len(t, report.Refusals, 1, "the daily ledger counts it")
				assert.Equal(t, int64(1), report.Refusals[0].Count)
			})
		}
	}
}
