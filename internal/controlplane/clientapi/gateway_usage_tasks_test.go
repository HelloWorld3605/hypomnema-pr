package clientapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func gatewayOnWorld(t *testing.T, w *world, clock platform.Clock) *modelgateway.Service {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: w.dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	return modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := w.svc.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{Name: p.Name, Kind: p.Kind, Models: p.Models}, nil
		}, func(context.Context, string) (string, error) { return "", nil })
}

// Scenario (issue #2168): the owner opens the Usage page's By Task view.
// - Dispatch A has 3 gateway rows (running, claude) on repo acme/payments.
// - Dispatch B has 1 worker-reported row (succeeded, agy) on repo acme/checkout.
// - A Bot chat has 2 gateway rows across two rotated chat keys.
// - An owner API key has 1 row and is excluded from By Task.
// - An old Dispatch row outside the 24h period is excluded from 24h and included in 7d.
// - A legacy dispatch key (NULL dispatch_id, dispatch-<26-char> name) is grouped with fallback title, never a bare id.
// The endpoint returns rows newest last-active first, honors model/account filters and pagination, and refuses
// non-owners and ledger periods (>30d).
type staticClock time.Time

func (c staticClock) Now() time.Time { return time.Time(c) }

func TestGatewayUsageByTaskEndpoint(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)
	clock := staticClock(now)

	w := newWorldAt(t, clock)
	gw := gatewayOnWorld(t, w, clock)
	w.srv.WithGatewayUsage(gw)
	ctx := t.Context()

	// Seed accounts so account_label and account_runtime resolve.
	accClaude, err := w.svc.AddAccount(ctx, "claude", "work@example.com")
	require.NoError(t, err)
	accAgy, err := w.svc.AddAccount(ctx, "agy", "neon@example.com")
	require.NoError(t, err)

	// Seed a Bot and a chat.
	w.exec(`INSERT INTO bots (id, name, created_at, updated_at) VALUES ('bot_ops', 'Ops Assistant', 1000, 1000)`)
	w.exec(`INSERT INTO chats (id, title, bot_id, created_at, updated_at)
		VALUES ('cht_deploy', 'Deploy checklist', 'bot_ops', 1000, 1000)`)

	// Seed Runs, Tasks, Conversations, and Dispatches.
	w.exec(`INSERT INTO runs (id, objective, status, created_by, repo, created_at, updated_at) VALUES
		('run_a', 'Add checkout retries', 'open', 'owner', 'acme/payments', 1000, 1000),
		('run_b', 'Fix webhook signature', 'finished', 'owner', 'acme/checkout', 1000, 1000)`)
	w.exec(`INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at) VALUES
		('tsk_a', 'run_a', 1, 'implementer',
			'Add exponential backoff to charge retries' || char(10) || 'Second line ignored',
			'running', 1000, 1000),
		('tsk_b', 'run_b', 1, 'implementer', 'Verify HMAC header before JSON decode', 'succeeded', 1000, 1000)`)
	w.exec(`INSERT INTO conversations
		(id, task_id, node_id, worktree, runtime, account_ref, status, created_at, updated_at) VALUES
		('cnv_a', 'tsk_a', 'nod_1', '/wt/a', 'claude', 'claude', 'open', 1000, 1000),
		('cnv_b', 'tsk_b', 'nod_1', '/wt/b', 'agy', 'agy', 'open', 1000, 1000)`)
	w.exec(`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, created_at, updated_at) VALUES
		('dsp_a', 'tsk_a', 'cnv_a', 'nod_1', 'running', 1000, 1000),
		('dsp_b', 'tsk_b', 'cnv_b', 'nod_1', 'succeeded', 1000, 1000)`)

	// Seed gateway_keys: Dispatch A, Dispatch B, two keys for chat cht_deploy, one owner key, one legacy dispatch key.
	w.exec(`INSERT INTO gateway_keys (id, name, key_hash, models, dispatch_id, chat_id, bot_id, created_at) VALUES
		('gwk_a', 'dispatch-aaaaaaaaaaaaaaaaaaaaaaaaaa', 'h_a', '["*"]', 'dsp_a', NULL, NULL, 1000),
		('gwk_b', 'dispatch-bbbbbbbbbbbbbbbbbbbbbbbbbb', 'h_b', '["*"]', 'dsp_b', NULL, NULL, 1000),
		('gwk_c1', 'chat-cccccccccccccccccccccccccc', 'h_c1', '["*"]', NULL, 'cht_deploy', 'bot_ops', 1000),
		('gwk_c2', 'chat-dddddddddddddddddddddddddd', 'h_c2', '["*"]', NULL, 'cht_deploy', 'bot_ops', 1000),
		('gwk_own', 'owner-cli', 'h_own', '["*"]', NULL, NULL, NULL, 1000),
		('gwk_leg', 'dispatch-eeeeeeeeeeeeeeeeeeeeeeeeee', 'h_leg', '["*"]', NULL, NULL, NULL, 1000)`)

	t1 := now.Add(-3 * time.Hour).UnixMilli()
	t2 := now.Add(-2 * time.Hour).UnixMilli()
	t3 := now.Add(-1 * time.Hour).UnixMilli()
	tChat1 := now.Add(-45 * time.Minute).UnixMilli()
	tChat2 := now.Add(-30 * time.Minute).UnixMilli()
	tWorker := now.Add(-10 * time.Minute).UnixMilli()
	tOld := now.Add(-48 * time.Hour).UnixMilli()

	// Insert usage rows:
	// - dsp_a: 3 gateway rows (t1, t2, t3)
	// - cht_deploy: 2 gateway rows across gwk_c1 and gwk_c2 (tChat1, tChat2)
	// - dsp_b: 1 worker row (tWorker) -> newest last-active
	// - gwk_own: 1 gateway row (should be excluded)
	// - gwk_leg: 1 row at tOld (outside 24h, inside 7d)
	w.exec(fmt.Sprintf(`INSERT INTO gateway_usage (
		id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens, reasoning_tokens,
		estimated, duration_ms, account_id, cost_micros, source, created_at
	) VALUES
		('gwu_a1', 'gwk_a', 'claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 1000, 200, 300, 100, 40, 0, 5000, '%s', 500, 'gateway', %d),
		('gwu_a2', 'gwk_a', 'claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 1500, 300, 400, 150, 60, 0, 6000, '%s', 700, 'gateway', %d),
		('gwu_a3', 'gwk_a', 'claude-sonnet-5-5', 'claude-subscription', 'claude-sonnet-5-5',
			1, 1, 'upstream_error', 500, 500, 100, 0, 0, 0, 0, 2000, '%s', 100, 'gateway', %d),
		('gwu_b1', 'gwk_b', 'antigravity/gemini-4-neon', 'antigravity', 'gemini-4-neon',
			1, 1, 'ok', 0, 4000, 800, 2000, 250, 300, 0, 45000, '%s', 900, 'worker', %d),
		('gwu_c1', 'gwk_c1', 'claude-sonnet-5-5', 'claude-subscription', 'claude-sonnet-5-5',
			1, 1, 'ok', 200, 600, 120, 100, 50, 10, 0, 3000, '%s', 200, 'gateway', %d),
		('gwu_c2', 'gwk_c2', 'claude-sonnet-5-5', 'claude-subscription', 'claude-sonnet-5-5',
			1, 1, 'ok', 200, 700, 180, 150, 25, 20, 0, 4000, '%s', 250, 'gateway', %d),
		('gwu_own', 'gwk_own', 'claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 999, 99, 0, 0, 0, 0, 1000, '%s', 100, 'gateway', %d),
		('gwu_leg', 'gwk_leg', 'claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 800, 90, 50, 0, 0, 0, 2500, '%s', 150, 'gateway', %d)`,
		accClaude.ID, t1,
		accClaude.ID, t2,
		accClaude.ID, t3,
		accAgy.ID, tWorker,
		accClaude.ID, tChat1,
		accClaude.ID, tChat2,
		accClaude.ID, tWorker,
		accClaude.ID, tOld,
	))

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	// Coordinator is refused (owner-only).
	denied, err := pi.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN24h,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, denied.StatusCode())

	// 24h returns 3 rows (dsp_b, cht_deploy, dsp_a), newest last-active first; owner key and 48h-old legacy key excluded.
	res, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN24h,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode(), string(res.Body))
	require.NotNil(t, res.JSON200)
	assert.False(t, res.JSON200.HasMore)
	require.Len(t, res.JSON200.Data, 3)

	// Row 0: Dispatch B (worker source, newest last-active).
	rowB := res.JSON200.Data[0]
	assert.Equal(t, openapi.GatewayTaskUsageKindDispatch, rowB.Kind)
	assert.Equal(t, "tsk_b", val(rowB.TaskId))
	assert.Equal(t, "Verify HMAC header before JSON decode", val(rowB.TaskTitle))
	assert.Equal(t, "acme/checkout", val(rowB.Repository))
	assert.Equal(t, "agy", val(rowB.Runtime))
	assert.Equal(t, "antigravity/gemini-4-neon", rowB.Model)
	assert.Equal(t, int64(1), rowB.ModelCount)
	assert.Equal(t, accAgy.ID, val(rowB.AccountId))
	assert.Equal(t, "neon@example.com", val(rowB.AccountLabel))
	assert.Equal(t, int64(1), rowB.Requests)
	assert.Equal(t, int64(0), rowB.GatewayRequests)
	assert.Equal(t, int64(1), rowB.WorkerTurns)
	assert.Equal(t, int64(4000), rowB.PromptTokens)
	assert.Equal(t, int64(2000), rowB.CachedTokens)
	assert.Equal(t, int64(250), rowB.CacheWriteTokens)
	assert.Equal(t, int64(800), rowB.CompletionTokens)
	assert.Equal(t, int64(300), rowB.ReasoningTokens)
	assert.Equal(t, int64(900), rowB.CostMicros)
	assert.Equal(t, int64(45000), rowB.DurationMs)
	assert.False(t, rowB.Running)

	// Row 1: Chat (grouped across both rotated chat keys).
	rowChat := res.JSON200.Data[1]
	assert.Equal(t, openapi.GatewayTaskUsageKindChat, rowChat.Kind)
	assert.Equal(t, "cht_deploy", val(rowChat.ChatId))
	assert.Equal(t, "Deploy checklist", val(rowChat.ChatTitle))
	assert.Equal(t, "Ops Assistant", val(rowChat.BotName))
	assert.Equal(t, "pi", val(rowChat.Runtime))
	assert.Equal(t, int64(2), rowChat.Requests)
	assert.Equal(t, int64(1300), rowChat.PromptTokens)
	assert.Equal(t, int64(250), rowChat.CachedTokens)
	assert.Equal(t, int64(75), rowChat.CacheWriteTokens)
	assert.Equal(t, int64(300), rowChat.CompletionTokens)
	assert.Equal(t, int64(30), rowChat.ReasoningTokens)
	assert.Equal(t, int64(450), rowChat.CostMicros)
	assert.False(t, rowChat.Running)

	// Row 2: Dispatch A (3 gateway rows, running, most frequent model is claude-opus-5-5 with 2 of 3).
	rowA := res.JSON200.Data[2]
	assert.Equal(t, openapi.GatewayTaskUsageKindDispatch, rowA.Kind)
	assert.Equal(t, "tsk_a", val(rowA.TaskId))
	assert.Equal(t, "Add exponential backoff to charge retries", val(rowA.TaskTitle))
	assert.Equal(t, "acme/payments", val(rowA.Repository))
	assert.Equal(t, "claude", val(rowA.Runtime))
	assert.Equal(t, "claude-opus-5-5", rowA.Model)
	assert.Equal(t, int64(2), rowA.ModelCount)
	assert.Equal(t, accClaude.ID, val(rowA.AccountId))
	assert.Equal(t, "work@example.com", val(rowA.AccountLabel))
	assert.Equal(t, int64(3), rowA.Requests)
	assert.Equal(t, int64(3), rowA.GatewayRequests)
	assert.Equal(t, int64(0), rowA.WorkerTurns)
	assert.Equal(t, int64(1), rowA.Failed)
	assert.Equal(t, int64(3000), rowA.PromptTokens)
	assert.Equal(t, int64(700), rowA.CachedTokens)
	assert.Equal(t, int64(250), rowA.CacheWriteTokens)
	assert.Equal(t, int64(600), rowA.CompletionTokens)
	assert.Equal(t, int64(100), rowA.ReasoningTokens)
	assert.Equal(t, int64(1300), rowA.CostMicros)
	assert.True(t, rowA.Running)

	// Model filter: only rows with claude-sonnet-5-5 (chat + Dispatch A's 1 sonnet row).
	byModel, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN24h,
		Model:  ptr("claude-sonnet-5-5"),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, byModel.StatusCode())
	require.Len(t, byModel.JSON200.Data, 2)
	assert.Equal(t, "cht_deploy", val(byModel.JSON200.Data[0].ChatId))
	assert.Equal(t, "tsk_a", val(byModel.JSON200.Data[1].TaskId))
	assert.Equal(t, int64(1), byModel.JSON200.Data[1].Requests)

	// Account filter: only accAgy -> only Dispatch B.
	byAcc, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period:    openapi.ListGatewayUsageTasksParamsPeriodN24h,
		AccountId: ptr(accAgy.ID),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, byAcc.StatusCode())
	require.Len(t, byAcc.JSON200.Data, 1)
	assert.Equal(t, "tsk_b", val(byAcc.JSON200.Data[0].TaskId))

	// Pagination: limit=2, offset=0 -> has_more=true; offset=2 -> 1 row, has_more=false.
	p1, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN24h,
		Limit:  ptr(2),
		Offset: ptr(0),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, p1.StatusCode())
	assert.Len(t, p1.JSON200.Data, 2)
	assert.True(t, p1.JSON200.HasMore)

	p2, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN24h,
		Limit:  ptr(2),
		Offset: ptr(2),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, p2.StatusCode())
	assert.Len(t, p2.JSON200.Data, 1)
	assert.False(t, p2.JSON200.HasMore)

	// 7d includes the 48h-old legacy dispatch key with fallback title (no bare id).
	week, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN7d,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, week.StatusCode())
	require.Len(t, week.JSON200.Data, 4)
	legacy := week.JSON200.Data[3]
	assert.Equal(t, openapi.GatewayTaskUsageKindDispatch, legacy.Kind)
	assert.Nil(t, legacy.TaskId)
	assert.Equal(t, "A removed Task", val(legacy.TaskTitle))
}

// Scenario (PR #2175 review P1): a chat changes model (creating a second gateway key) and is then deleted.
// Both keys' usage rows must stay grouped into one "A removed chat" row with 2 requests, while a second
// deleted chat under the same Bot stays its own separate row with 1 request.
func TestGatewayUsageByTaskGroupsDeletedChatAcrossModelChange(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)
	clock := staticClock(now)

	w := newWorldAt(t, clock)
	gw := gatewayOnWorld(t, w, clock)
	w.srv.WithGatewayUsage(gw)
	ctx := t.Context()

	// Use an orchestration service wired with gateway key revocations, as serve wires it.
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: w.dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clock, platform.NewID, orchestration.WithGatewayKeys(modelgateway.Revocations{}))

	w.exec(`INSERT INTO bots (id, name, created_at, updated_at) VALUES ('bot_ops', 'Ops Assistant', 1000, 1000)`)
	chatA, err := orch.CreateChat(ctx, "bot_ops", "Deploy checklist")
	require.NoError(t, err)
	chatB, err := orch.CreateChat(ctx, "bot_ops", "Release notes")
	require.NoError(t, err)

	// Chat A uses two keys (simulating a model change via coordinator/model.go).
	keyA1, _, err := gw.AddChatKey(ctx, chatA.ID, "bot_ops", "claude-opus-5-5")
	require.NoError(t, err)
	keyA2, _, err := gw.AddChatKey(ctx, chatA.ID, "bot_ops", "claude-sonnet-5-5")
	require.NoError(t, err)

	// Chat B under the same Bot uses one key.
	keyB1, _, err := gw.AddChatKey(ctx, chatB.ID, "bot_ops", "claude-opus-5-5")
	require.NoError(t, err)

	tA1 := now.Add(-30 * time.Minute).UnixMilli()
	tA2 := now.Add(-10 * time.Minute).UnixMilli()
	tB1 := now.Add(-20 * time.Minute).UnixMilli()

	w.exec(fmt.Sprintf(`INSERT INTO gateway_usage (
		id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens, reasoning_tokens,
		estimated, duration_ms, account_id, cost_micros, source, created_at
	) VALUES
		('gwu_a1', '%s', 'claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 600, 120, 100, 50, 10, 0, 3000, '', 200, 'gateway', %d),
		('gwu_a2', '%s', 'claude-sonnet-5-5', 'claude-subscription', 'claude-sonnet-5-5',
			1, 1, 'ok', 200, 700, 180, 150, 25, 20, 0, 4000, '', 250, 'gateway', %d),
		('gwu_b1', '%s', 'claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 500, 100, 80, 10, 5, 0, 2000, '', 150, 'gateway', %d)`,
		keyA1.ID, tA1,
		keyA2.ID, tA2,
		keyB1.ID, tB1,
	))

	owner, _ := w.token("web", bearertoken.Owner)

	// Before deletion: 2 rows (chat A with 2 requests, chat B with 1 request).
	before, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN24h,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, before.StatusCode())
	require.Len(t, before.JSON200.Data, 2)
	assert.Equal(t, int64(2), before.JSON200.Data[0].Requests)
	assert.Equal(t, int64(1), before.JSON200.Data[1].Requests)

	// Delete both chats.
	_, err = orch.DeleteChat(ctx, chatA.ID)
	require.NoError(t, err)
	_, err = orch.DeleteChat(ctx, chatB.ID)
	require.NoError(t, err)

	// After deletion: still 2 rows (deleted chat A keeps both requests in one row; deleted chat B stays separate).
	after, err := owner.ListGatewayUsageTasksWithResponse(ctx, &openapi.ListGatewayUsageTasksParams{
		Period: openapi.ListGatewayUsageTasksParamsPeriodN24h,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, after.StatusCode())
	require.Len(t, after.JSON200.Data, 2, "deleted chat A must stay grouped into one row and separate from deleted chat B")

	rowA := after.JSON200.Data[0]
	assert.Equal(t, openapi.GatewayTaskUsageKindChat, rowA.Kind)
	assert.Nil(t, rowA.ChatId)
	assert.Equal(t, "A removed chat", val(rowA.ChatTitle))
	assert.Equal(t, "Ops Assistant", val(rowA.BotName))
	assert.Equal(t, int64(2), rowA.Requests)
	assert.Equal(t, int64(1300), rowA.PromptTokens)
	assert.Equal(t, int64(450), rowA.CostMicros)

	rowB := after.JSON200.Data[1]
	assert.Equal(t, openapi.GatewayTaskUsageKindChat, rowB.Kind)
	assert.Nil(t, rowB.ChatId)
	assert.Equal(t, "A removed chat", val(rowB.ChatTitle))
	assert.Equal(t, "Ops Assistant", val(rowB.BotName))
	assert.Equal(t, int64(1), rowB.Requests)
	assert.Equal(t, int64(500), rowB.PromptTokens)
	assert.Equal(t, int64(150), rowB.CostMicros)
}
