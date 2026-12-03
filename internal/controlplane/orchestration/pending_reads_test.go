package orchestration

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// The reads of issue #1619. Each node's session reads its pending work on every wake, the scheduler reads the ready
// Tasks and drops old transcript items on every pass, and the pull-request follower reads the succeeded Tasks of open
// Runs. Each of them read a whole table on the server. These tests hold their results to what the rows say, computed
// here from whole-table reads, and their plans to the indexes that replaced the scans.

const (
	readsNow    = int64(1_000_000_000)
	readsDay    = int64(24 * 60 * 60 * 1000)
	readsCutoff = readsNow - 30*readsDay
)

// readsWorld is made-up data with several nodes, one of them busy, and a node id no node row has. created_at,
// answered_at and the Runs' times repeat, so ties are common, and ids are not in the order rows were written, so a
// tie is broken by the id, not by chance; every status of Dispatches, Tasks and questions occurs.
// A skewed world is shaped as the server's: most Runs closed, most Tasks and Dispatches finished, most answers
// delivered, so the rows the reads look for are few.
type readsWorld struct {
	nodes []string
}

// seedReadsWorld writes runs Runs and their Tasks, Dispatches, questions and transcript items.
func seedReadsWorld(ctx context.Context, t *testing.T, db *sql.DB, seed uint64, runs int, skewed bool) readsWorld {
	t.Helper()

	rng := rand.New(rand.NewPCG(seed, 1619)) //nolint:gosec // made-up data from a fixed seed, so that a failure repeats
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	exec := func(query string, args ...any) {
		t.Helper()

		_, err := tx.ExecContext(ctx, query, args...)
		require.NoError(t, err, query)
	}
	pick := func(options ...string) string { return options[rng.IntN(len(options))] }
	maybe := func(oneIn int, v any) any {
		if rng.IntN(oneIn) == 0 {
			return v
		}

		return nil
	}
	// rare picks from the few options in a skewed world one time in oneIn, else from the common ones; an even world
	// picks from all of them.
	rare := func(oneIn int, few, common []string) string {
		if !skewed {
			return pick(append(slices.Clone(few), common...)...)
		}

		if rng.IntN(oneIn) == 0 {
			return pick(few...)
		}

		return pick(common...)
	}

	world := readsWorld{nodes: []string{"nod_busy", "nod_b", "nod_c", "nod_d", "nod_e", "nod_ghost"}}
	for i, id := range world.nodes[:5] {
		exec(`INSERT INTO nodes (id, name, status, task_branches, created_at, updated_at) VALUES (?, ?, 'active', ?, 1, 1)`,
			id, id, i%2)
	}

	// Most Dispatches are on the busy node, as on the server.
	nodeOf := func() string {
		if rng.IntN(2) == 0 {
			return world.nodes[0]
		}

		return world.nodes[1+rng.IntN(len(world.nodes)-1)]
	}

	activeDispatch := []string{"queued", "starting", "running", "stopping", "unknown", "stop_unknown"}
	settledDispatch := []string{"succeeded", "failed", "canceled", "expired", "abandoned", "gated"}
	settledAt := func() any {
		switch rng.IntN(10) {
		case 0:
			return nil
		case 1:
			return readsCutoff
		default:
			return readsNow - rng.Int64N(60*readsDay)
		}
	}

	dispatchN, questionN := 0, 0

	for r := range runs {
		runID := fmt.Sprintf("run_%03d_%03d", rng.IntN(1000), r)
		exec(`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at) VALUES (?, 'o', ?, 'owner', ?, 1)`,
			runID, rare(8, []string{"open", "open"}, []string{"finished", "canceled"}), 1+rng.Int64N(int64(runs)/3+1))

		for pos := range 1 + rng.IntN(6) {
			taskID := fmt.Sprintf("tsk_%03d_%d", r, pos)
			status := rare(25, []string{"pending", "ready", "ready", "running", "blocked"},
				[]string{"succeeded", "succeeded", "failed", "canceled"})

			var blocked any
			if status == "blocked" {
				blocked = "gate"
			}

			notBefore := []any{nil, readsNow - 5, readsNow, readsNow + 5}[rng.IntN(4)]
			exec(`INSERT INTO tasks (id, run_id, position, profile, spec, status, blocked_reason, created_at, updated_at,
				not_before, cancel_requested_at, push_branch, start_from, pr_base)
				VALUES (?, ?, ?, 'p', 's', ?, ?, 1, 1, ?, ?, ?, ?, ?)`,
				taskID, runID, pos, status, blocked, notBefore, maybe(5, int64(3)),
				maybe(4, "b"), maybe(6, "main"), maybe(6, "main"))

			dispatches := rng.IntN(5)
			for k := range dispatches {
				dispatchN++
				id := fmt.Sprintf("dsp_%03d_%04d", rng.IntN(1000), dispatchN)
				status := pick(settledDispatch...)
				// Only a Task's last Dispatch may be active: one active Dispatch a Task.
				if k == dispatches-1 {
					status = rare(15, activeDispatch, settledDispatch)
				}

				var failure, cause, settled any

				switch status {
				case "failed":
					failure = pick("rate_limited", "rate_limited", "worker_error", "lost")
				case "unknown", "stop_unknown":
					cause = "lease_lost"
				}

				if slices.Contains(settledDispatch, status) {
					settled = settledAt()
				}

				node := nodeOf()
				exec(`INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, close_reason,
					created_at, updated_at) VALUES (?, ?, ?, 'w', 'claude', 'acc', 'closed', 'interrupted', 1, 1)`,
					"cnv_"+id, taskID, node)
				exec(`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, epoch, failure_class,
					unknown_cause, created_at, updated_at, settled_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)`,
					id, taskID, "cnv_"+id, node, status, rng.IntN(3), failure, cause, 1+rng.Int64N(20), settled)

				for seq := range rng.IntN(4) {
					exec(`INSERT INTO dispatch_items (dispatch_id, seq, kind, data, created_at) VALUES (?, ?, 'message', '{}', 1)`,
						id, seq+1)
				}

				for n := range rng.IntN(3) {
					questionN++
					qStatus := pick("answered", "answered", "canceled", "open")
					mode := pick("wait", "wait", "gate")
					// One open wait a Dispatch and one open Gate a Task: open only the first, and only waits.
					if qStatus == "open" && (n > 0 || mode != "wait") {
						qStatus = "answered"
					}

					var answer, by, answeredAt, delivered, reason any

					switch qStatus {
					case "answered":
						answer, by, answeredAt = "{}", "owner", 1+rng.Int64N(10)
						if skewed && rng.IntN(10) > 0 {
							delivered = int64(50)
						} else {
							delivered = maybe(2, int64(50))
						}
					case "canceled":
						reason = "dispatch_ended"
					}

					exec(`INSERT INTO questions (id, dispatch_id, task_id, run_id, mode, addressed_to, text, options, status,
						cancel_reason, answer, answered_by, answered_at, delivered_at, created_at, updated_at)
						VALUES (?, ?, ?, ?, ?, 'owner', 'q', '[]', ?, ?, ?, ?, ?, ?, 1, 1)`,
						fmt.Sprintf("qst_%03d_%04d", rng.IntN(1000), questionN), id, taskID, runID, mode, qStatus, reason, answer, by,
						answeredAt, delivered)
				}
			}
		}
	}

	require.NoError(t, tx.Commit())

	return world
}

// readsRows reads every row of a query into maps by column name: the whole-table reads the results are checked by.
func readsRows(ctx context.Context, t *testing.T, db *sql.DB, query string) []map[string]any {
	t.Helper()

	rows, err := db.QueryContext(ctx, query)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	require.NoError(t, err)

	var out []map[string]any

	for rows.Next() {
		values := make([]any, len(cols))
		pointers := make([]any, len(cols))

		for i := range values {
			pointers[i] = &values[i]
		}

		require.NoError(t, rows.Scan(pointers...))

		row := make(map[string]any, len(cols))
		for i, c := range cols {
			row[c] = values[i]
		}

		out = append(out, row)
	}

	require.NoError(t, rows.Err())

	return out
}

// readsText and readsInt read a column of readsRows, which holds TEXT as string and INTEGER as int64.
func readsText(v any) string {
	s, ok := v.(string)
	if !ok {
		panic(fmt.Sprintf("%v is not text", v))
	}

	return s
}

func readsInt(v any) int64 {
	n, ok := v.(int64)
	if !ok {
		panic(fmt.Sprintf("%v is not an integer", v))
	}

	return n
}

func byKey(rows []map[string]any, key string) map[string]map[string]any {
	out := make(map[string]map[string]any, len(rows))
	for _, r := range rows {
		out[readsText(r[key])] = r
	}

	return out
}

// readsExpected is what each read must return, worked out in Go from every row of the tables.
type readsExpected struct {
	queued, stopping, answers map[string][]string
	stoppingEpochs            map[string][]int64
	schedulable               [][2]string
	succeeded                 []string
	itemsOld, itemsLeft       int
}

func expectedReads(ctx context.Context, t *testing.T, db *sql.DB, nodes []string) readsExpected {
	t.Helper()

	nodeRows := byKey(readsRows(ctx, t, db, `SELECT id, task_branches FROM nodes`), "id")
	runs := byKey(readsRows(ctx, t, db, `SELECT id, status, created_at FROM runs`), "id")
	tasks := byKey(readsRows(ctx, t, db, `SELECT id, run_id, position, status, not_before, cancel_requested_at,
		push_branch, start_from, pr_base FROM tasks`), "id")
	dispatches := readsRows(ctx, t, db, `SELECT rowid AS rid, id, task_id, node_id, status, epoch, failure_class,
		created_at, settled_at FROM dispatches`)
	dispatchByID := byKey(dispatches, "id")
	questions := readsRows(ctx, t, db, `SELECT id, dispatch_id, mode, status, answered_at, delivered_at FROM questions`)
	items := readsRows(ctx, t, db, `SELECT dispatch_id FROM dispatch_items`)

	exp := readsExpected{
		queued: map[string][]string{}, stopping: map[string][]string{}, answers: map[string][]string{},
		stoppingEpochs: map[string][]int64{},
	}

	// Dispatches sorted as the queries order them: created_at, then id.
	sorted := slices.Clone(dispatches)
	slices.SortFunc(sorted, func(a, b map[string]any) int {
		return cmp.Or(cmp.Compare(readsInt(a["created_at"]), readsInt(b["created_at"])),
			strings.Compare(readsText(a["id"]), readsText(b["id"])))
	})

	for _, node := range nodes {
		for _, d := range sorted {
			if d["node_id"] != node {
				continue
			}

			switch d["status"] {
			case "queued":
				n, known := nodeRows[node]
				task := tasks[readsText(d["task_id"])]
				plain := task["push_branch"] == nil && task["start_from"] == nil && task["pr_base"] == nil

				if known && (readsInt(n["task_branches"]) != 0 || plain) {
					exp.queued[node] = append(exp.queued[node], readsText(d["id"]))
				}
			case "stopping":
				exp.stopping[node] = append(exp.stopping[node], readsText(d["id"]))
				exp.stoppingEpochs[node] = append(exp.stoppingEpochs[node], readsInt(d["epoch"]))
			}
		}

		var waiting []map[string]any

		for _, q := range questions {
			d := dispatchByID[readsText(q["dispatch_id"])]
			if d["node_id"] == node && q["mode"] == "wait" && q["status"] == "answered" && q["delivered_at"] == nil {
				waiting = append(waiting, q)
			}
		}

		slices.SortFunc(waiting, func(a, b map[string]any) int {
			return cmp.Or(cmp.Compare(readsInt(a["answered_at"]), readsInt(b["answered_at"])),
				strings.Compare(readsText(a["id"]), readsText(b["id"])))
		})

		for _, q := range waiting {
			exp.answers[node] = append(exp.answers[node], readsText(q["id"]))
		}
	}

	// A Task's latest Dispatch: the highest created_at, then the highest rowid.
	latest := map[string]map[string]any{}

	for _, d := range dispatches {
		task := readsText(d["task_id"])
		if l, ok := latest[task]; !ok || readsInt(d["created_at"]) > readsInt(l["created_at"]) ||
			(d["created_at"] == l["created_at"] && readsInt(d["rid"]) > readsInt(l["rid"])) {
			latest[task] = d
		}
	}

	type taskOfRun struct {
		task, run map[string]any
	}

	var ready, succeeded []taskOfRun

	for _, task := range tasks {
		run := runs[readsText(task["run_id"])]
		if run["status"] != "open" {
			continue
		}

		switch task["status"] {
		case "ready":
			if task["cancel_requested_at"] != nil {
				continue
			}

			l := latest[readsText(task["id"])]
			if task["not_before"] == nil || readsInt(task["not_before"]) <= readsNow ||
				(l != nil && l["failure_class"] == "rate_limited") {
				ready = append(ready, taskOfRun{task, run})
			}
		case "succeeded":
			succeeded = append(succeeded, taskOfRun{task, run})
		}
	}

	slices.SortFunc(ready, func(a, b taskOfRun) int {
		return cmp.Or(cmp.Compare(readsInt(a.run["created_at"]), readsInt(b.run["created_at"])),
			strings.Compare(readsText(a.run["id"]), readsText(b.run["id"])),
			cmp.Compare(readsInt(a.task["position"]), readsInt(b.task["position"])))
	})

	for _, r := range ready {
		exp.schedulable = append(exp.schedulable, [2]string{readsText(r.task["id"]), readsText(r.run["id"])})
	}

	slices.SortFunc(succeeded, func(a, b taskOfRun) int {
		return cmp.Or(strings.Compare(readsText(a.run["id"]), readsText(b.run["id"])),
			cmp.Compare(readsInt(a.task["position"]), readsInt(b.task["position"])))
	})

	for _, r := range succeeded {
		exp.succeeded = append(exp.succeeded, readsText(r.task["id"]))
	}

	for _, item := range items {
		settled := dispatchByID[readsText(item["dispatch_id"])]["settled_at"]
		if settled != nil && readsInt(settled) < readsCutoff {
			exp.itemsOld++
		} else {
			exp.itemsLeft++
		}
	}

	return exp
}

// Scenario: issue #1619. The indexes and the rewritten joins change how the reads find their rows, not which rows,
// in which order, or how many items the clean-up deletes. Several nodes, a busy one, a node id with no node row,
// ties of created_at and answered_at, every status, waiting and rate-limited Tasks, canceled Tasks, closed Runs,
// delivered and undelivered answers, and settled times on both sides of the cut-off and on it.
func TestPendingReadsReturnWhatTheRowsSay(t *testing.T) {
	t.Parallel()

	for seed := range uint64(6) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			db := openMigrated(t)
			world := seedReadsWorld(ctx, t, db, seed, 120, false)
			exp := expectedReads(ctx, t, db, world.nodes)
			q := store.New(db)

			// The made-up data reaches every case it is for.
			require.NotEmpty(t, exp.queued[world.nodes[0]])
			require.NotEmpty(t, exp.stopping["nod_ghost"])
			require.NotEmpty(t, exp.answers[world.nodes[0]])
			require.NotEmpty(t, exp.schedulable)
			require.NotEmpty(t, exp.succeeded)
			require.Positive(t, exp.itemsOld)
			require.Positive(t, exp.itemsLeft)

			for _, node := range append(slices.Clone(world.nodes), "nod_none") {
				queued, err := q.ListQueuedDispatchesOfNode(ctx, node)
				require.NoError(t, err)

				var ids []string
				for _, d := range queued {
					ids = append(ids, d.ID)
				}

				assert.Equal(t, exp.queued[node], ids, "queued of %s", node)

				stops, err := q.ListStoppingDispatchesOfNode(ctx, node)
				require.NoError(t, err)

				ids = nil

				var epochs []int64

				for _, s := range stops {
					ids, epochs = append(ids, s.ID), append(epochs, s.Epoch)
				}

				assert.Equal(t, exp.stopping[node], ids, "stopping of %s", node)
				assert.Equal(t, exp.stoppingEpochs[node], epochs, "stopping epochs of %s", node)

				answers, err := q.ListUndeliveredAnswersOfNode(ctx, node)
				require.NoError(t, err)

				ids = nil
				for _, a := range answers {
					ids = append(ids, a.ID)
				}

				assert.Equal(t, exp.answers[node], ids, "answers of %s", node)
			}

			ready, err := q.ListSchedulableTasks(ctx, readsNow)
			require.NoError(t, err)

			var pairs [][2]string
			for _, r := range ready {
				pairs = append(pairs, [2]string{r.TaskID, r.Run.ID})
			}

			assert.Equal(t, exp.schedulable, pairs)

			succeeded, err := q.SucceededTasksOfOpenRuns(ctx)
			require.NoError(t, err)

			var ids []string
			for _, task := range succeeded {
				ids = append(ids, task.ID)
			}

			assert.Equal(t, exp.succeeded, ids)

			deleted, err := q.DeleteDispatchItemsSettledBefore(ctx, sql.NullInt64{Int64: readsCutoff, Valid: true})
			require.NoError(t, err)
			assert.Equal(t, int64(exp.itemsOld), deleted)

			var left int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_items`).Scan(&left))
			assert.Equal(t, exp.itemsLeft, left)

			again := expectedReads(ctx, t, db, world.nodes)
			assert.Zero(t, again.itemsOld, "an item older than the cut-off is left")
		})
	}
}

// pendingReadPlans returns the plan of each read of issue #1619, by the read's name.
func pendingReadPlans(ctx context.Context, t *testing.T, db *sql.DB) map[string]string {
	t.Helper()

	recorder := &queryRecorder{DB: db}
	q := store.New(recorder)
	plans := map[string]string{}
	plan := func(name string, err error) {
		t.Helper()
		require.NoError(t, err)

		plans[name] = queryPlan(ctx, t, db, recorder.query, recorder.args...)
	}

	_, err := q.ListQueuedDispatchesOfNode(ctx, "nod_busy")
	plan("queued", err)
	_, err = q.ListStoppingDispatchesOfNode(ctx, "nod_busy")
	plan("stopping", err)
	_, err = q.ListUndeliveredAnswersOfNode(ctx, "nod_busy")
	plan("answers", err)
	_, err = q.ListSchedulableTasks(ctx, readsNow)
	plan("ready", err)
	_, err = q.SucceededTasksOfOpenRuns(ctx)
	plan("succeeded", err)

	// The plan of the delete, without deleting.
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	_, err = store.New(&execRecorder{tx: tx, recorder: recorder}).DeleteDispatchItemsSettledBefore(ctx,
		sql.NullInt64{Int64: readsCutoff, Valid: true})
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())

	plans["clean-up"] = queryPlan(ctx, t, db, recorder.query, recorder.args...)

	return plans
}

// execRecorder runs statements in a transaction and keeps the last one in a queryRecorder.
type execRecorder struct {
	store.DBTX

	tx       *sql.Tx
	recorder *queryRecorder
}

func (r *execRecorder) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	r.recorder.query, r.recorder.args = query, args

	return r.tx.ExecContext(ctx, query, args...)
}

// Scenario: issue #1619. Each read finds its rows by an index that holds only them, with and without the statistics
// of ANALYZE (the server has none), on empty tables and on skewed ones. Going back to a whole-table read, or to the
// index of all a node's Dispatches, fails here. A SCAN of the small partial index is the good plan: the step that
// reads a table is named, not the word SCAN.
func TestPendingReadsUseTheirIndexes(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name    string
		runs    int
		skewed  bool
		analyze bool
	}{
		{name: "empty"},
		{name: "empty, analyzed", analyze: true},
		{name: "even", runs: 80},
		{name: "even, analyzed", runs: 80, analyze: true},
		{name: "skewed", runs: 400, skewed: true},
		{name: "skewed, analyzed", runs: 400, skewed: true, analyze: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			db := openMigrated(t)

			if c.runs > 0 {
				seedReadsWorld(ctx, t, db, 7, c.runs, c.skewed)
			}

			if c.analyze {
				_, err := db.ExecContext(ctx, `ANALYZE`)
				require.NoError(t, err)
			}

			var stats int
			require.NoError(t, db.QueryRowContext(ctx,
				`SELECT count(*) FROM sqlite_schema WHERE name = 'sqlite_stat1'`).Scan(&stats))

			if stats > 0 {
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_stat1`).Scan(&stats))
			}

			assert.Equal(t, c.analyze, stats > 0, "statistics")

			plans := pendingReadPlans(ctx, t, db)
			lines := func(name string) []string { return strings.Split(plans[name], "\n") }

			assert.Contains(t, plans["queued"], "SEARCH d USING INDEX dispatches_node_queued (node_id=?)", plans["queued"])
			assert.Contains(t, plans["stopping"], "SEARCH dispatches USING INDEX dispatches_node_stopping (node_id=?)",
				plans["stopping"])

			// The answers are read from the few undelivered ones, then their Dispatch by its key.
			assert.Equal(t, "SCAN q USING INDEX questions_undelivered_answers", lines("answers")[0], plans["answers"])
			assert.Contains(t, plans["answers"], "SEARCH d USING INDEX sqlite_autoindex_dispatches_1 (id=?)",
				plans["answers"])

			// With statistics of evenly spread data (half the Runs open, a fifth of the Tasks ready), SQLite goes
			// through the Runs instead, to each one's ready Tasks: that reads no whole table of Tasks either.
			if !c.analyze || c.skewed {
				assert.Contains(t, plans["ready"], "SCAN t USING INDEX tasks_ready", plans["ready"])
			} else {
				assert.Regexp(t, `t USING INDEX (tasks_ready|tasks_run_status \(run_id=\? AND status=\?\))`,
					plans["ready"], plans["ready"])
			}

			assert.NotContains(t, lines("ready"), "SCAN t", plans["ready"])

			// The open Runs first, read from the index that holds only them (runs_open_repo, issue #1780), then each
			// one's succeeded Tasks.
			assert.Equal(t, "SCAN r USING INDEX runs_open_repo", lines("succeeded")[0], plans["succeeded"])
			assert.Contains(t, plans["succeeded"], "SEARCH t USING INDEX tasks_run_status (run_id=? AND status=?)",
				plans["succeeded"])

			assert.Contains(t, plans["clean-up"], "SEARCH d USING COVERING INDEX dispatches_settled (settled_at<?)",
				plans["clean-up"])
			assert.NotContains(t, lines("clean-up"), "SCAN d", plans["clean-up"])

			for name, plan := range plans {
				assert.NotContains(t, plan, "dispatches_node_created", "%s reads all a node's Dispatches", name)
			}
		})
	}
}
