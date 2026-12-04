package modelgateway_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Issue #1817 (follow-up of PR #1760): 12 targets on primary where 11 close the connection and the 12th misses the
// first-event deadline, followed by a fallback that answers 200. Counting repeats keeps the deadline within the
// 500-character storage limit.
func TestReviewMovesOnClippingHidesFirstEventDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var primarySpec strings.Builder
		primarySpec.WriteString("name: primary\ntargets:\n")
		handlers := make(map[string]http.HandlerFunc, 13)
		for i := 1; i <= 11; i++ {
			name := fmt.Sprintf("p%d", i)
			fmt.Fprintf(&primarySpec, "  - {provider: %s, model: up-%d}\n", name, i)
			handlers[name] = func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
		}
		primarySpec.WriteString("  - {provider: p12, model: up-12}\n")
		handlers["p12"] = silentAfter(t, make(chan struct{}))

		var backupCalls atomic.Int32
		handlers["p13"] = answersAfter(0, &backupCalls)

		upstream, network := pipeProvider(t, byProvider(handlers))
		providers := make([]*httptest.Server, 13)
		for i := range providers {
			providers[i] = upstream
		}
		g, key := botTransportGateway(
			t,
			primarySpec.String(),
			[]string{"name: backup\ntargets: [{provider: p13, model: up-13}]\n"},
			providers...,
		)
		g.server.DialProviders(t, network.dial)

		status, _, body := g.call(t, key, askPrimaryStream)
		require.Equal(t, http.StatusOK, status, body)
		assert.EqualValues(t, 1, backupCalls.Load())

		usage := g.lastUsage(t)
		assert.Equal(t, "backup", usage.Model)
		assert.Equal(t, 13, usage.Attempts)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Equal(
			t,
			`provider of model "primary": connection closed ×11; provider of model "primary": no first event for 1m`,
			usage.MovedOnReason,
		)
		assert.LessOrEqual(t, utf8.RuneCountInString(usage.MovedOnReason), 500)
	})
}

// Issue #1817: when distinct earlier failures alone exceed the 500-character storage limit, a later missed first-event
// deadline is still kept within the limit.
func TestMovedOnReasonKeepsFirstEventDeadlineWhenDistinctReasonsExceedLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backups := make([]string, 0, 13)
		for i := 1; i <= 11; i++ {
			backups = append(backups, fmt.Sprintf("name: fallback-%02d\ntargets: [{provider: p1, model: up-1}]\n", i))
		}
		backups = append(backups, "name: deadline-model\ntargets: [{provider: p2, model: up-2}]\n")
		backups = append(backups, "name: last\ntargets: [{provider: p3, model: up-3}]\n")

		var lastCalls atomic.Int32
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
			"p2": silentAfter(t, make(chan struct{})),
			"p3": answersAfter(0, &lastCalls),
		}), primaryTarget, backups...)

		status, _, body := g.call(t, key, askPrimaryStream)
		require.Equal(t, http.StatusOK, status, body)
		assert.EqualValues(t, 1, lastCalls.Load())

		usage := g.lastUsage(t)
		assert.Equal(t, "last", usage.Model)
		assert.Equal(t, 14, usage.Attempts)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Contains(t, usage.MovedOnReason, `provider of model "deadline-model": no first event for 1m`)
		assert.Contains(t, usage.MovedOnReason, `provider of model "primary": connection closed`)
		assert.LessOrEqual(t, utf8.RuneCountInString(usage.MovedOnReason), 500)
	})
}
