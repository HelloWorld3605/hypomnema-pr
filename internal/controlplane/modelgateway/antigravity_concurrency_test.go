package modelgateway_test

import (
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// An Antigravity account has no limit on requests in flight in the gateway: a 429 rests the model of that account
// and the request moves to the next account (owner, 2026-12-05, issue #1959; CLIProxyAPI, opencode-antigravity-auth,
// omp and the Hermes plugins cap none).

// together is a backend handler that holds each request until want of them are in flight at once, or until a
// deadline passes, then answers it with answer; peak is the most it saw in flight at once.
type together struct {
	want   int
	answer http.HandlerFunc

	mu       sync.Mutex
	inFlight int
	peak     int
	all      chan struct{}
}

func newTogether(want int, answer http.HandlerFunc) *together {
	return &together{want: want, answer: answer, all: make(chan struct{})}
}

func (b *together) handle(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.inFlight++
	b.peak = max(b.peak, b.inFlight)
	if b.inFlight == b.want {
		close(b.all)
	}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		b.inFlight--
		b.mu.Unlock()
	}()

	// A gateway that sent them one at a time would never have want in flight: each waits its deadline instead.
	select {
	case <-b.all:
	case <-time.After(2 * time.Second):
	case <-r.Context().Done():
	}

	b.answer(w, r)
}

func (b *together) peakSeen() int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.peak
}

// Scenario (issue #1959): an agent fires five requests at once on one Antigravity account. All five reach Google at
// once and are answered; none is held back, queued or refused with queue_full or queue_timeout.
func TestFiveRequestsOnOneAntigravityAccountReachGoogleAtOnce(t *testing.T) {
	t.Parallel()

	const n = 5

	upstream := newTogether(n, stream(geminiEvents...))
	backend, got := cloudCode(t, upstream.handle)
	g := newAntigravityGateway(t, backend, &googleAccount{})

	var wg sync.WaitGroup

	for range n {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
			assert.NotContains(t, body, "queue_full")
			assert.NotContains(t, body, "queue_timeout")
		})
	}

	wg.Wait()

	assert.Equal(t, n, upstream.peakSeen(), "the five were in flight at Google at once")
	assert.Equal(t, n, got.calls())
}

// Scenario (issue #1959): five images are asked at once of one Antigravity account. All five reach Google at once.
func TestFiveImagesOnOneAntigravityAccountReachGoogleAtOnce(t *testing.T) {
	t.Parallel()

	const n = 5

	upstream := newTogether(n, answerWith(http.StatusOK, antigravityImageAnswer))
	backend, got := imageBackend(t, "/v1internal:generateContent", upstream.handle)
	subs := &imageAccounts{all: []imageAccount{{id: "g_1", runtime: "antigravity", project: "p"}}}
	g := newImageGateway(t, subs, "", backend.URL)

	var wg sync.WaitGroup

	for range n {
		wg.Go(func() {
			status, _, body := g.post(t, "/v1/images/generations", g.key, `{"prompt":"a fox","provider":"antigravity"}`)
			assert.Equal(t, http.StatusOK, status, body)
			assert.NotContains(t, body, "queue_full")
			assert.NotContains(t, body, "queue_timeout")
		})
	}

	wg.Wait()

	assert.Equal(t, n, upstream.peakSeen(), "the five were in flight at Google at once")
	assert.Equal(t, n, got.calls())
}

// rateLimited is Google's 429 RESOURCE_EXHAUSTED for a rate limit, with the wait it names in RetryInfo.
const rateLimited = `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"Resource has been exhausted.",` +
	`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"},` +
	`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"40s"}]}}`

// Scenario (unchanged by issue #1959): Google answers the first account 429 RESOURCE_EXHAUSTED with a retryDelay.
// That model of that account rests for the delay and the request moves to the next account; the next request goes
// to the next account at once, without asking Google under the first.
func TestA429WithRetryDelayRestsTheAccountsModelAndTheNextAccountServes(t *testing.T) {
	t.Parallel()

	var first atomic.Int32

	backend, _ := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer access-0" {
			first.Add(1)
			plain(http.StatusTooManyRequests, rateLimited)(w, r)

			return
		}

		stream(geminiEvents...)(w, r)
	})
	g := newAntigravityGateway(t, backend, &googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}})

	for range 3 {
		status, _, body := g.call(t, g.key, askFlash+`}`)
		require.Equal(t, http.StatusOK, status, body)
	}

	assert.Equal(t, int32(1), first.Load(), "the first account's model rests: Google is asked under it once")

	rest := g.server.AntigravityModelRest("acc_1", "gemini-3.8-flash-high")
	assert.WithinDuration(t, time.Now().Add(40*time.Second), rest.Until, 5*time.Second, "the delay Google named")
	assert.Equal(t, modelgateway.CoolingRateLimit, rest.Code)
}

// noCapacity is Google's 503 when it has no room for a model, which counts against the model's circuit breaker.
const noCapacity = `{"error":{"code":503,"status":"UNAVAILABLE","message":"No capacity available for model",` +
	`"details":[{"reason":"MODEL_CAPACITY_EXHAUSTED"}]}}`

// Scenario (issue #1959): Google has no room for the model five times and its circuit breaker opens. Once its
// cooldown is over, ten requests arrive at once on two accounts that no longer limit their requests: the breaker
// lets exactly one through as its half-open probe, and refuses the other nine with model_circuit_open while the probe
// runs. The probe's success closes it, and the next request goes to Google again.
func TestAHalfOpenAntigravityModelAdmitsOneProbeWhileManyRequestsArrive(t *testing.T) {
	t.Parallel()

	var healthy atomic.Bool

	release := make(chan struct{})
	backend, got := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			plain(http.StatusServiceUnavailable, noCapacity)(w, r)

			return
		}

		select {
		case <-release:
		case <-r.Context().Done():
		}

		stream(geminiEvents...)(w, r)
	})
	clock := newTestClock()
	g := newClockedAntigravityGateway(t, clock, backend, modelgateway.Config{
		Subscriptions: &googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}},
	})

	for range 5 {
		status, _, body := g.call(t, g.key, askFlash+`}`)
		require.Equal(t, http.StatusServiceUnavailable, status, body)
	}

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusServiceUnavailable, status, body)
	require.Contains(t, body, "model_circuit_open", "five failures open the breaker")

	before := got.calls()

	healthy.Store(true)
	clock.Advance(31 * time.Second)

	const n = 10

	var (
		wg      sync.WaitGroup
		refused atomic.Int32
		served  atomic.Int32
	)

	for range n {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)

			switch {
			case status == http.StatusOK:
				served.Add(1)
			case status == http.StatusServiceUnavailable && strings.Contains(body, "model_circuit_open"):
				refused.Add(1)
			default:
				t.Errorf("unexpected answer %d: %s", status, body)
			}
		})
	}

	// The nine are refused while the probe is still at Google.
	require.Eventually(t, func() bool { return refused.Load() == n-1 && got.calls() == before+1 },
		10*time.Second, time.Millisecond, "nine refused, one probe at Google")

	close(release)
	wg.Wait()

	assert.Equal(t, int32(1), served.Load(), "the probe was served")
	assert.Equal(t, before+1, got.calls(), "one probe reached Google")

	status, _, body = g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, before+2, got.calls(), "the probe closed the breaker")
}

// Scenario (issue #1959): forty requests at once over three accounts, the first of which Google answers 429 with a
// retryDelay. Every request is answered, served by the other two accounts, and when they are all over no request of
// the gateway's is left running or waiting.
//
// Not parallel: the goroutines it counts are the whole process's.
//
//nolint:paralleltest // It reads every goroutine of the process.
func TestManyRequestsOverThreeAntigravityAccountsLeaveNothingBehind(t *testing.T) {
	backend, _ := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer access-0" {
			plain(http.StatusTooManyRequests, rateLimited)(w, r)

			return
		}

		time.Sleep(time.Millisecond)
		stream(geminiEvents...)(w, r)
	})
	g := newAntigravityGateway(t, backend,
		&googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2", "acc_3"}}})

	const n = 40

	var wg sync.WaitGroup

	for i := range n {
		wg.Go(func() {
			ask := askFlash + `}`
			if i%2 == 1 {
				ask = askFlash + `,"stream":true}`
			}

			status, _, body := g.call(t, g.key, ask)
			assert.Equal(t, http.StatusOK, status, body)
		})
	}

	wg.Wait()

	assert.Eventually(t, func() bool { return gatewayGoroutines() == "" }, 10*time.Second, 10*time.Millisecond,
		"a request of the gateway's is still running or waiting:\n%s", gatewayGoroutines())
}

// gatewayGoroutines are the stacks of the goroutines that run in the gateway's request code, empty when none does.
func gatewayGoroutines() string {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]

	var left []string

	for stack := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(stack, "modelgateway.(*Server).") {
			left = append(left, stack)
		}
	}

	return strings.Join(left, "\n\n")
}
