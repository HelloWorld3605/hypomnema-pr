package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// restartClock is a clock a test moves, so a restarted control plane stands at the same moment and a weekly reset
// can be crossed without waiting.
type restartClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *restartClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *restartClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// Scenario (issue #1826, review of PR #1829): a Claude account's week is used up and its reset is four days out.
// The answer that says so is kept in the limit history. The control plane rests the account: no request reaches
// Anthropic before the reset, the same before and after a restart over the same store, and at the reset the account
// serves again. On the reviewed head the restarted service forgot the stored week and sent the request.
func TestAStoredClaudeWeekKeepsItsAccountOutAcrossARestart(t *testing.T) {
	t.Parallel()

	t0 := time.Now().UTC().Truncate(time.Second)
	weekReset := t0.Add(4 * 24 * time.Hour)

	var calls atomic.Int32

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.2")
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Reset", strconv.FormatInt(t0.Add(2*time.Hour).Unix(), 10))
		w.Header().Set("Anthropic-Ratelimit-Unified-7d-Utilization", "1")
		w.Header().Set("Anthropic-Ratelimit-Unified-7d-Reset", strconv.FormatInt(weekReset.Unix(), 10))
		_, _ = fmt.Fprint(w, claudeRestartAnswer)
	}))
	t.Cleanup(backend.Close)

	clock := &restartClock{now: t0}
	path := sqlitetest.Migrated(t, orchestration.Migrate)
	keyring := keygen(t, "test")
	model := "name: sol\ntargets:\n  - {provider: claude-subscription, model: claude-sonnet-5-5}\n"
	first := startLimitRestartWorld(t, clock, path, keyring, "claude", model, backend.URL, true, "")
	t.Cleanup(first.close)

	status, _, body := first.ask(t)
	require.Equal(t, http.StatusOK, status, body)
	require.EqualValues(t, 1, calls.Load())

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		readings, err := first.gateway.StoredLimitReadings(t.Context())
		if !assert.NoError(c, err) {
			return
		}

		var kept bool

		for _, r := range readings {
			if r.WindowName == subscription.WindowWeek && r.UsedPercent == 100 && r.ResetsAt.Equal(weekReset) {
				kept = true
			}
		}

		assert.True(c, kept, "the week and its own reset are stored")
	}, 2*time.Second, 10*time.Millisecond)

	status, _, body = first.ask(t)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.EqualValues(t, 1, calls.Load(), "before the restart no request reaches Anthropic")

	first.close()
	second := startLimitRestartWorld(t, clock, path, keyring, "claude", model, backend.URL, false, first.key)
	t.Cleanup(second.close)

	status, _, body = second.ask(t)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.EqualValues(t, 1, calls.Load(), "after the restart the stored week still keeps a request off Anthropic")

	clock.advance(4*24*time.Hour + time.Second)

	status, _, body = second.ask(t)
	require.Equal(t, http.StatusOK, status, body)
	assert.EqualValues(t, 2, calls.Load(), "at the week's reset the account serves again")
}

// Scenario (issue #1826, review of PR #1829): the same for a Codex account, whose week resets in nineteen days.
// The stored week keeps the account out across a restart and lets it serve from its reset.
func TestAStoredCodexWeekKeepsItsAccountOutAcrossARestart(t *testing.T) {
	t.Parallel()

	t0 := time.Now().UTC().Truncate(time.Second)
	weekReset := t0.Add(19 * 24 * time.Hour)

	var calls atomic.Int32

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Codex-Primary-Used-Percent", "20")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.Header().Set("X-Codex-Primary-Reset-At", strconv.FormatInt(t0.Add(2*time.Hour).Unix(), 10))
		w.Header().Set("X-Codex-Secondary-Used-Percent", "100")
		w.Header().Set("X-Codex-Secondary-Window-Minutes", "10080")
		w.Header().Set("X-Codex-Secondary-Reset-At", strconv.FormatInt(weekReset.Unix(), 10))
		_, _ = fmt.Fprint(w, codexRestartAnswer)
	}))
	t.Cleanup(backend.Close)

	clock := &restartClock{now: t0}
	path := sqlitetest.Migrated(t, orchestration.Migrate)
	keyring := keygen(t, "test")
	model := "name: sol\ntargets:\n  - {provider: codex-subscription, model: gpt-6.1-sol}\n"
	first := startLimitRestartWorld(t, clock, path, keyring, "codex", model, backend.URL, true, "")
	t.Cleanup(first.close)

	status, _, body := first.ask(t)
	require.Equal(t, http.StatusOK, status, body)
	require.EqualValues(t, 1, calls.Load())

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		readings, err := first.gateway.StoredLimitReadings(t.Context())
		if !assert.NoError(c, err) {
			return
		}

		var kept bool

		for _, r := range readings {
			if r.WindowName == subscription.WindowWeek && r.UsedPercent == 100 && r.ResetsAt.Equal(weekReset) {
				kept = true
			}
		}

		assert.True(c, kept, "the week and its own reset are stored")
	}, 2*time.Second, 10*time.Millisecond)

	first.close()
	second := startLimitRestartWorld(t, clock, path, keyring, "codex", model, backend.URL, false, first.key)
	t.Cleanup(second.close)

	status, _, body = second.ask(t)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.EqualValues(t, 1, calls.Load(), "after the restart the stored week still keeps a request off ChatGPT")

	clock.advance(19*24*time.Hour + time.Second)

	status, _, body = second.ask(t)
	require.Equal(t, http.StatusOK, status, body)
	assert.EqualValues(t, 2, calls.Load(), "at the week's reset the account serves again")
}

// limitRestartWorld is one control plane process over a SQLite file: its subscription service, gateway and key.
type limitRestartWorld struct {
	clock   *restartClock
	closeDB func() error
	gateway *modelgateway.Service
	mux     *http.ServeMux
	key     string
	stop    context.CancelFunc
	history <-chan struct{}
}

// startLimitRestartWorld builds a control plane process over path as Run does: the subscription service, the
// gateway, the recorder of the limit history, and the readings the history stored kept before the first request.
func startLimitRestartWorld(
	t *testing.T, clock *restartClock, path, keyring, runtime, model, backendURL string, seed bool, key string,
) *limitRestartWorld {
	t.Helper()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: path})
	require.NoError(t, err)

	var nextID atomic.Int64

	newID := func(prefix string) string { return fmt.Sprintf("%s_%03d", prefix, nextID.Add(1)) }
	orch := orchestration.New(db, clock, newID)
	entry, err := vault.ParseKeyring(keyring, "test")
	require.NoError(t, err)

	secrets := vault.New(db, clock, newID, entry, nil)
	logger := slog.New(slog.DiscardHandler)

	var vendor subscription.Vendor
	if runtime == "codex" {
		vendor = codexRestartVendor{Codex: subscription.NewCodex(backendURL, clock), model: "gpt-6.1-sol"}
	} else {
		vendor = subscription.NewClaude(subscription.ClaudeOptions{}, clock)
	}

	subs := subscription.New(orch, secrets, clock, logger, vendor)

	if seed {
		_, err = orch.SaveAccountLogin(ctx, orchestration.AccountLogin{
			Runtime: runtime, ExternalID: "ext-" + runtime, Label: runtime + "-a",
		}, func(string) string { return vault.Ref(runtime + "-a") })
		require.NoError(t, err)

		_, err = secrets.Create(ctx, vault.NewSecret{
			Name: runtime + "-a", Kind: vault.KindOAuthTokenSet,
			Payload: vault.Payload{vault.KeyAccessToken: "access-" + runtime, vault.KeyRefreshToken: "renewal"},
		})
		require.NoError(t, err)
	}

	gateway := modelgateway.New(db, clock, newID, gatewayProviders(orch),
		func(context.Context, string) (string, error) { return "", nil })
	mux := http.NewServeMux()
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: subs}, ClaudeBaseURL: backendURL, CodexBaseURL: backendURL,
	}).Register(mux)

	if seed {
		_, err = gateway.ApplyModel(ctx, model)
		require.NoError(t, err)

		_, key, err = gateway.AddKey(ctx, "test", []string{"sol"}, nil)
		require.NoError(t, err)
	}

	recording, stop := context.WithCancel(ctx)
	history := subs.StartLimitHistory(recording, gateway.RecordLimitReading)
	restoreLimitHistory(recording, subs, gateway, logger)

	return &limitRestartWorld{
		clock: clock, closeDB: db.Close, gateway: gateway, mux: mux, key: key, stop: stop, history: history,
	}
}

// ask sends one chat request through the gateway as a client does.
func (w *limitRestartWorld) ask(t *testing.T) (int, http.Header, string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"sol","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+w.key)

	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)

	return rec.Code, rec.Header(), rec.Body.String()
}

// close stops the recorder and closes the store, as a process ending does.
func (w *limitRestartWorld) close() {
	if w.stop != nil {
		w.stop()
		<-w.history
		w.stop = nil
	}

	if w.closeDB != nil {
		_ = w.closeDB()
		w.closeDB = nil
	}
}

// codexRestartVendor is Codex whose account list names the model the test asks for, without asking ChatGPT for it.
type codexRestartVendor struct {
	*subscription.Codex
	model string
}

func (v codexRestartVendor) Models(context.Context, subscription.Token) ([]subscription.ServedModel, error) {
	return []subscription.ServedModel{{Name: v.model, Remaining: -1}}, nil
}

const claudeRestartAnswer = "event: x\ndata: " +
	`{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":1}}}` + "\n\n" +
	"event: x\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}` + "\n\n" +
	"event: x\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
	"event: x\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` +
	"\n\n" +
	"event: x\ndata: " + `{"type":"message_stop"}` + "\n\n"

const codexRestartAnswer = "event: x\ndata: " + `{"type":"response.created","response":{"id":"resp_1"}}` + "\n\n" +
	"event: x\ndata: " + `{"type":"response.output_text.delta","item_id":"msg_1","delta":"hi"}` + "\n\n" +
	"event: x\ndata: " + `{"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":1}}}` +
	"\n\n"
