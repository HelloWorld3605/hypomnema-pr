package orchestration

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario: issue #1897. Hot orchestration reads used to scan full tables or build temp B-trees on every poll or
// placement write transaction. Each query below must use its targeted partial or composite index.
func TestHotOrchestrationQueryPlansUseIndexes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	t.Run("ListAnsweredGatewayModels", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListAnsweredGatewayModels(ctx, 1)
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "SEARCH d USING COVERING INDEX dispatches_model_created", plan)
		assert.NotContains(t, plan, "SCAN d\n", plan)
		assert.Contains(t, plan, "SEARCH k USING INDEX gateway_keys_dispatch", plan)
		assert.Contains(t, plan, "SEARCH u USING INDEX gateway_usage_key", plan)
	})

	t.Run("ListPendingApprovals", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListPendingApprovals(ctx, store.ListPendingApprovalsParams{MaxRows: 200})
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "USING INDEX approvals_pending", plan)
		assert.NotContains(t, plan, "TEMP B-TREE", plan)
	})

	t.Run("ListApprovals", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListApprovals(ctx, store.ListApprovalsParams{MaxRows: 200})
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "USING INDEX approvals_created", plan)
		assert.NotContains(t, plan, "TEMP B-TREE", plan)
	})

	t.Run("ListOpenQuestions", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListOpenQuestions(ctx, store.ListOpenQuestionsParams{
			AddressedTo: "owner", MaxRows: 500,
		})
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "USING INDEX questions_open", plan)
		assert.NotContains(t, plan, "TEMP B-TREE", plan)
	})

	t.Run("ListQuestions", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListQuestions(ctx, store.ListQuestionsParams{MaxRows: 500})
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "USING INDEX questions_created", plan)
		assert.NotContains(t, plan, "TEMP B-TREE", plan)
	})

	t.Run("ListOpenTodos", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListOpenTodos(ctx, store.ListOpenTodosParams{
			States: `["proposed","open","doing","review"]`, Now: 1000, StaleBefore: 500, Lim: 51,
		})
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "USING INDEX todos_open_due", plan)
		assert.NotContains(t, plan, "TEMP B-TREE", plan)
	})

	t.Run("CountOpenTodos", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).CountOpenTodos(ctx, store.CountOpenTodosParams{
			AnyState: 1, Now: 1000, NeedsYou: 1, StaleBefore: 500,
		})
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "USING INDEX todos_open_due", plan)
	})

	t.Run("TaskThatPushed", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).TaskThatPushed(ctx, store.TaskThatPushedParams{Branch: "main", Sha: "abc"})
		require.ErrorIs(t, err, sql.ErrNoRows)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "SEARCH e USING COVERING INDEX dispatch_effects_git_push_done", plan)
		assert.NotContains(t, plan, "SCAN e", plan)
		assert.NotContains(t, plan, "TEMP B-TREE", plan)
	})

	t.Run("ListBoardTasks", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListBoardTasks(ctx, store.ListBoardTasksParams{Since: 1000, Lim: 200})
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "SEARCH t1 USING INDEX tasks_run_status", plan)
		assert.Contains(t, plan, "SEARCH t2 USING COVERING INDEX tasks_updated", plan)
		assert.NotContains(t, plan, "SCAN tasks", plan)
		assert.NotContains(t, plan, "SCAN t", plan)
	})

	t.Run("ListPendingChannelMessages", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).ListPendingChannelMessages(ctx, "main")
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "SEARCH channel_messages USING INDEX channel_messages_pending", plan)
		assert.NotContains(t, plan, "SCAN channel_messages", plan)
		assert.NotContains(t, plan, "TEMP B-TREE", plan)
	})
}
