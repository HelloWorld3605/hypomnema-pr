package modelgateway_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// workersOn says the accounts native agy workers run under (issue #1956).
type workersOn []string

func (w workersOn) AgyWorkerAccounts(context.Context) ([]string, error) { return w, nil }

// Scenario: a native agy worker runs under an Antigravity account (issue #1956). The gateway counts that account
// busy while it does, so that Google sees one session of it at a time: a request is served under the other account,
// and with no other it is refused as by an account at its limit, which the client waits out.
func TestAnAccountAnAgyWorkerRunsIsBusyForTheGateway(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, stream(geminiEvents...))
	subs := &googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}}
	g := newAntigravityGatewayWithConfig(t, backend, modelgateway.Config{
		Subscriptions: subs, AgyWorkers: workersOn{"acc_1"},
	})

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)

	sent, _ := got.last(t)
	assert.Equal(t, "Bearer acc_2-access-0", sent.Get("Authorization"), "the worker's account is left alone")

	alone := &googleAccount{accounts: accounts{ids: []string{"acc_1"}}}
	quiet, calls := cloudCode(t, stream(geminiEvents...))
	single := newAntigravityGatewayWithConfig(t, quiet, modelgateway.Config{
		Subscriptions: alone, AgyWorkers: workersOn{"acc_1"},
	})

	status, _, body = single.call(t, single.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, "limit of requests in flight")
	assert.Zero(t, calls.calls(), "Google is not asked under the worker's account")
}
