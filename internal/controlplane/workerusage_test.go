package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// usageWorld is a control plane with the model gateway and the node API wired as Run wires them for a worker's
// usage (issue #2118), and one node connected on its socket that runs agy, Claude Code and Codex.
type usageWorld struct {
	t       *testing.T
	svc     *orchestration.Service
	gateway *modelgateway.Service
	conn    *websocket.Conn
	reports int
}

func newUsageWorld(t *testing.T) *usageWorld {
	t.Helper()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	logger := slog.New(slog.DiscardHandler)
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	gateway := modelgateway.New(db, platform.SystemClock{}, platform.NewID, gatewayProviders(svc),
		func(context.Context, string) (string, error) { return "", nil })

	mux := http.NewServeMux()
	nodeapi.New(svc, logger).
		WithAgyCredentials(func(context.Context, string) (nodeproto.AgyCredentials, error) {
			return nodeproto.AgyCredentials{AccessToken: "ya29.worker", RefreshToken: "1//refresh"}, nil
		}).
		WithWorkerUsage(workerUsage{gateway: gateway, providerOf: egressProviderOf(svc)}.Record).
		Register(mux)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	for _, source := range []string{
		"name: gateway\nkind: model_gateway\nmodels: [claude-opus-5-5]\n",
		"name: antigravity-subscription\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n",
	} {
		_, err = svc.Profiles().ApplyProvider(ctx, "", source)
		require.NoError(t, err)
	}

	for _, source := range []string{
		"name: agy-worker\ndescription: d\nruntime: agy\n" +
			"model: {provider: antigravity-subscription, name: gemini-4-neon-high}\n",
		"name: claude-worker\ndescription: d\nruntime: claude\nmodel: {provider: gateway, name: claude-opus-5-5}\n",
		"name: codex-own\ndescription: d\nruntime: codex\n",
	} {
		_, _, err = svc.Profiles().ApplyProfile(ctx, "", source)
		require.NoError(t, err)
	}

	_, token, err := svc.AddNode(ctx, "node_a", 4)
	require.NoError(t, err)

	hello, err := json.Marshal(nodeproto.HelloRequest{
		InstanceID: "inst_1", DaemonVersion: "test", WorktreeRoot: "/srv/wt",
		Runtimes: []nodeproto.RuntimeInfo{
			{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.5.24"},
			{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "2.1.319"},
			{Runtime: "codex", Path: "/usr/local/bin/codex", Version: "0.159.0"},
		},
	})
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+nodeproto.PathHello, bytes.NewReader(hello))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	//nolint:bodyclose // the library closes the body of a successful upgrade
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+nodeproto.PathSocket,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.CloseNow() })

	return &usageWorld{t: t, svc: svc, gateway: gateway, conn: conn}
}

// dispatch makes a Task of the profile, takes its offer and starts it, and returns the offer.
func (w *usageWorld) dispatch(profile string) nodeproto.Offer {
	w.t.Helper()

	ctx := w.t.Context()

	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "o", CreatedBy: "owner"})
	require.NoError(w.t, err)
	_, err = w.svc.CreateTasks(ctx, run.ID, []orchestration.NewTask{{Ref: "a", Profile: profile, Spec: profile}})
	require.NoError(w.t, err)

	sch, err := w.svc.Schedule(ctx)
	require.NoError(w.t, err)
	require.Len(w.t, sch.Created, 1)

	var offer nodeproto.Offer
	require.NoError(w.t, json.Unmarshal(w.next(nodeproto.TypeOffer).Payload, &offer))

	ack := w.report("", nodeproto.Report{Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID})
	require.Equal(w.t, nodeproto.AckCommitted, ack.Status, ack.Error)

	ack = w.report("", nodeproto.Report{
		Kind: nodeproto.ReportStarted, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: jsonOf(w.t, nodeproto.Started{ProcessRef: "pid:42@1", CLISessionRef: "s-1"}),
	})
	require.Equal(w.t, nodeproto.AckCommitted, ack.Status, ack.Error)

	return offer
}

func (w *usageWorld) next(typ nodeproto.Type) nodeproto.Message {
	w.t.Helper()

	ctx, cancel := context.WithTimeout(w.t.Context(), 5*time.Second)
	defer cancel()

	for {
		var msg nodeproto.Message
		require.NoError(w.t, wsjson.Read(ctx, w.conn, &msg))

		if msg.Type == typ {
			return msg
		}
	}
}

// report sends a report under id, a fresh one when empty, and returns its acknowledgement.
func (w *usageWorld) report(id string, r nodeproto.Report) nodeproto.ReportAck {
	w.t.Helper()

	if id == "" {
		w.reports++
		id = fmt.Sprintf("rep_%d", w.reports)
	}

	r.ReportID = id

	msg, err := nodeproto.Encode(nodeproto.TypeReport, r)
	require.NoError(w.t, err)
	require.NoError(w.t, wsjson.Write(w.t.Context(), w.conn, msg))

	var ack nodeproto.ReportAck
	require.NoError(w.t, json.Unmarshal(w.next(nodeproto.TypeReportAck).Payload, &ack))
	require.Equal(w.t, id, ack.ReportID)

	return ack
}

func (w *usageWorld) rows(filter modelgateway.UsageRequestsFilter) []modelgateway.Usage {
	w.t.Helper()

	rows, _, err := w.gateway.UsageRequests(w.t.Context(), "24h", filter, 200, 0)
	require.NoError(w.t, err)

	return rows
}

func jsonOf(t *testing.T, v any) json.RawMessage {
	t.Helper()

	raw, err := json.Marshal(v)
	require.NoError(t, err)

	return raw
}

// twoTurns are two turns of a native agy worker, as its node reports each when it ends.
func twoTurns(at time.Time) []nodeproto.TurnUsage {
	return []nodeproto.TurnUsage{
		{Turn: 1, At: at, DurationMs: 61_000,
			Usage: nodeproto.Usage{Input: 1200, Output: 300, CacheRead: 50_000, CacheWrite: 40, Reasoning: 120}},
		{Turn: 2, At: at.Add(2 * time.Minute), DurationMs: 9_000,
			Usage: nodeproto.Usage{Input: 800, Output: 90, CacheRead: 70_000, Reasoning: 30}},
	}
}

// turnReport is the report of a turn, as the node's daemon sends it (kind turn_usage).
func turnReport(dispatchID string, turn nodeproto.TurnUsage, t *testing.T) nodeproto.Report {
	return nodeproto.Report{Kind: "turn_usage", DispatchID: dispatchID, Epoch: 1, Payload: jsonOf(t, turn)}
}

// Scenario (issue #2118): a native agy worker calls Google from its node, so the gateway never sees its turns. Its
// node reports each turn as it ends; each becomes a usage row like the gateway's own Antigravity request, before the
// Dispatch ends: its time, the model under the Antigravity provider, the account, the Dispatch's key, its tokens
// (the prompt counting the cache's parts, the thought tokens the reasoning), its cost at the price book's price, and
// the source worker. A turn reported again, under its id or a new one after a restart, adds no row. The accounts'
// and the models' shares count the rows, the source filter finds them, and the Task's "reported by the runtime",
// from the finished report's sum, is the sum of its rows.
func TestANativeAgyWorkersTurnsAreUsageRows(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newUsageWorld(t)

	account, err := w.svc.SaveAccountLogin(ctx, orchestration.AccountLogin{
		Runtime: "antigravity", ExternalID: "g-1", Email: "worker@example.com",
	}, func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)

	offer := w.dispatch("agy-worker")
	require.Equal(t, account.ID, offer.AccountRef)
	require.Equal(t, "gemini-4-neon-high", offer.Model)

	turns := twoTurns(time.Now().Add(-time.Hour).Truncate(time.Millisecond).UTC())
	for _, turn := range turns {
		ack := w.report(fmt.Sprintf("rep_%s_u%d", offer.DispatchID, turn.Turn), turnReport(offer.DispatchID, turn, t))
		require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)
	}

	rows := w.rows(modelgateway.UsageRequestsFilter{})
	require.Len(t, rows, 2, "one row a turn, as each ends")

	key, err := w.gateway.DispatchUsageKey(ctx, offer.DispatchID)
	require.NoError(t, err)

	price, ok := prices.Lookup("antigravity_subscription", "gemini-4-neon-high")
	require.True(t, ok, "the book prices the model")

	// Newest first.
	for i, turn := range []nodeproto.TurnUsage{turns[1], turns[0]} {
		row, u := rows[i], turn.Usage

		assert.Equal(t, modelgateway.UsageSourceWorker, row.Source)
		assert.True(t, turn.At.Equal(row.CreatedAt), "row %d at %s, turn at %s", i, row.CreatedAt, turn.At)
		assert.Equal(t, "antigravity-subscription/gemini-4-neon-high", row.Model)
		assert.Equal(t, "antigravity-subscription", row.Provider)
		assert.Equal(t, "gemini-4-neon-high", row.UpstreamModel)
		assert.Equal(t, account.ID, row.AccountID)
		assert.Equal(t, key.ID, row.KeyID)
		assert.Equal(t, key.Name, row.KeyName)
		assert.Equal(t, modelgateway.OutcomeOK, row.Outcome)
		assert.Equal(t, time.Duration(turn.DurationMs)*time.Millisecond, row.Duration)
		assert.Equal(t, modelgateway.Tokens{
			Prompt: u.Input + u.CacheRead + u.CacheWrite, Completion: u.Output, Cached: u.CacheRead,
			CacheWrite: u.CacheWrite, Reasoning: u.Reasoning,
		}, row.Tokens)

		want := prices.Cost(price, prices.Tokens{
			Input: u.Input + u.CacheRead + u.CacheWrite, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Output: u.Output,
		})
		if assert.NotNil(t, row.CostMicros, "row %d is priced", i) {
			assert.Equal(t, want, *row.CostMicros)
		}
	}

	// The first turn again under its id, and under a new one, as a node sends it again after a restart.
	ack := w.report(fmt.Sprintf("rep_%s_u1", offer.DispatchID), turnReport(offer.DispatchID, turns[0], t))
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)
	ack = w.report("", turnReport(offer.DispatchID, turns[0], t))
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	// The Dispatch ends with the sum of its turns.
	var sum nodeproto.Usage
	for _, turn := range turns {
		sum.Input += turn.Usage.Input
		sum.Output += turn.Usage.Output
		sum.CacheRead += turn.Usage.CacheRead
		sum.CacheWrite += turn.Usage.CacheWrite
		sum.Reasoning += turn.Usage.Reasoning
	}

	ack = w.report("", nodeproto.Report{
		Kind: nodeproto.ReportFinished, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: jsonOf(t, nodeproto.Finished{Summary: "added the button", Exit: nodeproto.Exit{Kind: "exited"},
			Usage: &sum}),
	})
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	assert.Len(t, w.rows(modelgateway.UsageRequestsFilter{}), 2, "a turn reported again adds no row")
	assert.Len(t, w.rows(modelgateway.UsageRequestsFilter{Source: modelgateway.UsageSourceWorker}), 2)
	assert.Empty(t, w.rows(modelgateway.UsageRequestsFilter{Source: modelgateway.UsageSourceGateway}))

	// The Task's "reported by the runtime" is the sum of its rows, and none of them counts as a gateway request.
	var fromRows orchestration.Usage
	for _, r := range rows {
		fromRows.Input += r.Tokens.Prompt - r.Tokens.Cached - r.Tokens.CacheWrite
		fromRows.Output += r.Tokens.Completion
		fromRows.CacheRead += r.Tokens.Cached
		fromRows.CacheWrite += r.Tokens.CacheWrite
		fromRows.Reasoning += r.Tokens.Reasoning
	}

	used, err := w.svc.TaskUsage(ctx, offer.TaskID)
	require.NoError(t, err)
	assert.Equal(t, fromRows, used.Reported)
	assert.Zero(t, used.Requests, "a worker's turns are not the gateway's requests")

	// The accounts' and the models' shares count the rows, over the request rows and over the daily ledger.
	for _, period := range []string{"24h", "90d"} {
		report, err := w.gateway.Usage(ctx, period, 0)
		require.NoError(t, err)

		var tokens int64
		for _, r := range rows {
			tokens += r.Tokens.Prompt + r.Tokens.Completion
		}

		byAccount := groupOf(report.ByAccount, account.ID)
		if assert.NotNil(t, byAccount, "%s: the account's share", period) {
			assert.Equal(t, int64(2), byAccount.Requests, period)
			assert.Equal(t, tokens, byAccount.Prompt+byAccount.Completion, period)
		}

		byModel := groupOf(report.ByModel, "antigravity-subscription/gemini-4-neon-high")
		if assert.NotNil(t, byModel, "%s: the model's share", period) {
			assert.Equal(t, int64(2), byModel.Requests, period)
			assert.Equal(t, tokens, byModel.Prompt+byModel.Completion, period)
		}
	}
}

func groupOf(groups []modelgateway.UsageGroup, id string) *modelgateway.UsageGroup {
	for i := range groups {
		if groups[i].ID == id {
			return &groups[i]
		}
	}

	return nil
}

// Scenario (issue #2118): only a worker that calls its model from its node has its turns recorded. A Claude Code
// worker reaches its model through the gateway, which records each request, and a Codex worker under an account its
// node holds is not one the page counts: a turn either reports adds no row.
func TestOnlyANativeAgyWorkersTurnsAreRecorded(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newUsageWorld(t)

	_, err := w.svc.AddAccount(ctx, "codex", "acct_1")
	require.NoError(t, err)

	for _, profile := range []string{"claude-worker", "codex-own"} {
		offer := w.dispatch(profile)

		for _, turn := range twoTurns(time.Now().UTC()) {
			ack := w.report("", turnReport(offer.DispatchID, turn, t))
			require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)
		}
	}

	assert.Empty(t, w.rows(modelgateway.UsageRequestsFilter{}))
}
