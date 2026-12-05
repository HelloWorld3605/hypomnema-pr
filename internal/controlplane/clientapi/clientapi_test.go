package clientapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// world is a control plane with the client API over a real database.
type world struct {
	t       *testing.T
	svc     *orchestration.Service
	dbPath  string
	secrets *vault.Service
	// exec runs a statement on the control plane's database, for a test that puts it in a state no request makes.
	exec func(query string)
	// srv is the server under test, for a test that wires more into it.
	srv *Server
	url string
	// mux is the client API's routes, for a test that serves them another way.
	mux *http.ServeMux
	// stop is the server's shutdown signal.
	stop chan struct{}
	// workers are the Dispatches a test drives, by the id of a question they asked.
	workers map[string]*worker
	// pi plays the coordinator's supervisor.
	pi *fakeCoordinator
}

const testRunCoordinator = "test-run-coordinator"

func newWorld(t *testing.T) *world {
	t.Helper()

	return newWorldAt(t, platform.SystemClock{})
}

// newWorldAt is newWorld whose control plane reads clock, for a test that moves time.
func newWorldAt(t *testing.T, clock platform.Clock) *world {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, clock, platform.NewID)
	// Share links' tokens are sealed in a vault, as the control plane wires it (issue #996).
	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keys, nil)
	svc.WithShareVault(secrets.Copies())
	_, _, err = svc.AddToken(t.Context(), testRunCoordinator, bearertoken.Coordinator)
	require.NoError(t, err)

	stop := make(chan struct{})
	pi := &fakeCoordinator{live: make(chan coordinator.Frame, 16)}
	srv := New(svc, slog.New(slog.DiscardHandler), stop).WithCoordinator(pi).WithRunCoordinator(testRunCoordinator)
	srv.heartbeat = 50 * time.Millisecond

	mux := http.NewServeMux()
	require.NoError(t, srv.Register(mux))

	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	t.Cleanup(func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
	})

	exec := func(query string) {
		_, err := db.ExecContext(t.Context(), query)
		require.NoError(t, err)
	}

	return &world{
		t: t, svc: svc, dbPath: path, secrets: secrets, exec: exec, srv: srv, url: hs.URL, mux: mux, stop: stop,
		workers: map[string]*worker{}, pi: pi,
	}
}

// token adds a token and returns a client that sends it.
func (w *world) token(name string, kind bearertoken.Kind) (*openapi.ClientWithResponses, orchestration.Token) {
	w.t.Helper()

	tok, secret, err := w.svc.AddToken(w.t.Context(), name, kind)
	require.NoError(w.t, err)

	return w.client(secret), tok
}

func (w *world) client(secret string) *openapi.ClientWithResponses {
	w.t.Helper()

	c, err := openapi.NewClientWithResponses(w.url+BasePath, openapi.WithRequestEditorFn(
		func(_ context.Context, r *http.Request) error {
			if secret != "" {
				r.Header.Set("Authorization", "Bearer "+secret)
			}

			return nil
		}))
	require.NoError(w.t, err)

	return c
}

func (w *world) createRun(c *openapi.ClientWithResponses, objective string) openapi.Run {
	w.t.Helper()

	resp, err := c.CreateRunWithResponse(w.t.Context(), &openapi.CreateRunParams{},
		openapi.NewRun{Objective: objective, Repo: ptr("kl3inIT/demo")})
	require.NoError(w.t, err)
	require.Equal(w.t, http.StatusCreated, resp.StatusCode(), string(resp.Body))

	return *resp.JSON201
}

func errorCode(t *testing.T, body []byte, status, want int) openapi.ErrorCode {
	t.Helper()
	require.Equal(t, want, status, string(body))

	var e struct {
		Code openapi.ErrorCode `json:"code"`
	}
	require.NoError(t, json.Unmarshal(body, &e))

	return e.Code
}

// Every operation in the contract has a policy, and no policy names an
// operation that does not exist (Omnara's openapi_policies_test.go). An
// operation tagged gateway is the model gateway's, which takes a gateway key
// and is not served here (issue #907).
func TestEveryOperationHasAPolicy(t *testing.T) {
	t.Parallel()

	spec, err := loadSpec()
	require.NoError(t, err)

	ops := map[string]bool{}
	for _, item := range spec.Paths.Map() {
		for _, op := range item.Operations() {
			if slices.Contains(op.Tags, "gateway") {
				assert.NotContains(t, policies, op.OperationID, "a gateway route is not the client API's")

				continue
			}

			ops[op.OperationID] = true
			assert.Contains(t, policies, op.OperationID)
		}
	}

	for id := range policies {
		assert.True(t, ops[id], "policy for unknown operation %s", id)
	}
}

func TestRequestsNeedAValidToken(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, tok := w.token("laptop", bearertoken.Coordinator)

	unknown, err := bearertoken.Generate(bearertoken.Owner)
	require.NoError(t, err)

	revoked, _ := w.token("old", bearertoken.Owner)
	old, err := w.svc.ListTokens(t.Context())
	require.NoError(t, err)

	for _, tk := range old {
		if tk.Name == "old" {
			require.NoError(t, w.svc.RevokeToken(t.Context(), tk.ID))
		}
	}

	for name, c := range map[string]*openapi.ClientWithResponses{
		"none": w.client(""), "malformed": w.client("hyp_owner_v1_x"), "unknown": w.client(unknown), "revoked": revoked,
	} {
		resp, err := c.GetMeWithResponse(t.Context())
		require.NoError(t, err)
		assert.Equal(t, openapi.Unauthorized, errorCode(t, resp.Body, resp.StatusCode(), http.StatusUnauthorized), name)
		assert.Contains(t, resp.HTTPResponse.Header.Get("WWW-Authenticate"), "Bearer", name)
	}

	c, _ := w.token("web", bearertoken.Owner)
	me, err := c.GetMeWithResponse(t.Context())
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, me.StatusCode())
	assert.Equal(t, openapi.Me{Id: me.JSON200.Id, Name: "web", Kind: openapi.TokenKindOwner}, *me.JSON200)
	assert.NotEqual(t, tok.ID, me.JSON200.Id)
}

func TestRequestsAreValidatedAgainstTheContract(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)

	resp, err := c.CreateRunWithResponse(t.Context(), nil, openapi.NewRun{Objective: ""})
	require.NoError(t, err)
	assert.Equal(t, openapi.ValidationFailed, errorCode(t, resp.Body, resp.StatusCode(), http.StatusBadRequest))

	// A repository is a registered name, owner/name or a URL, so the service reads it, not the contract.
	resp, err = c.CreateRunWithResponse(t.Context(), nil, openapi.NewRun{Objective: "x", Repo: ptr("not a repo")})
	require.NoError(t, err)
	assert.Equal(t, openapi.InvalidRequest, errorCode(t, resp.Body, resp.StatusCode(), http.StatusBadRequest))

	limit := 1000
	runs, err := c.ListRunsWithResponse(t.Context(), &openapi.ListRunsParams{Limit: &limit})
	require.NoError(t, err)
	assert.Equal(t, openapi.ValidationFailed, errorCode(t, runs.Body, runs.StatusCode(), http.StatusBadRequest))

	missing, err := http.Get(w.url + BasePath + "/nothing") //nolint:noctx // A plain request to an unknown path.
	require.NoError(t, err)

	body, err := io.ReadAll(missing.Body)
	require.NoError(t, err)
	require.NoError(t, missing.Body.Close())
	assert.Equal(t, openapi.NotFound, errorCode(t, body, missing.StatusCode, http.StatusNotFound))

	big := strings.NewReader(`{"objective":"` + strings.Repeat("x", maxBodyBytes) + `"}`)
	tooLarge, err := c.CreateRunWithBodyWithResponse(t.Context(), nil, "application/json", big)
	require.NoError(t, err)
	assert.Equal(t, openapi.RequestTooLarge,
		errorCode(t, tooLarge.Body, tooLarge.StatusCode(), http.StatusRequestEntityTooLarge))
}

// Scenario: a coordinator on the laptop creates a Run and its Tasks. It
// coordinates that Run; another coordinator reads it but cannot change it;
// the owner can.
func TestACoordinatorChangesOnlyItsOwnRuns(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	laptop, laptopTok := w.token("laptop", bearertoken.Coordinator)
	w.srv.WithRunCoordinator(laptopTok.Name)
	other, _ := w.token("other", bearertoken.Coordinator)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	run := w.createRun(laptop, "add a health page")
	assert.Equal(t, laptopTok.ID, val(run.CoordinatorTokenId))
	assert.Equal(t, "laptop", run.CreatedBy)

	tasks, err := laptop.CreateTasksWithResponse(ctx, run.Id, nil, openapi.NewTasks{Tasks: []openapi.NewTask{
		{Ref: "a", Spec: "write the handler"},
		{Ref: "b", Spec: "write its test", DependsOn: &[]string{"a"}},
	}})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, tasks.StatusCode(), string(tasks.Body))
	require.Len(t, tasks.JSON201.Data, 2)
	assert.Equal(t, openapi.TaskStatusReady, tasks.JSON201.Data[0].Status)
	assert.Equal(t, openapi.TaskStatusPending, tasks.JSON201.Data[1].Status)

	got, err := other.GetRunWithResponse(ctx, run.Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, got.StatusCode())
	assert.Len(t, got.JSON200.Tasks, 2, "every token reads every Run")

	cancel, err := other.CancelTaskWithResponse(ctx, tasks.JSON201.Data[1].Id)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, cancel.Body, cancel.StatusCode(), http.StatusForbidden))

	more, err := other.CreateTasksWithResponse(ctx, run.Id, nil, openapi.NewTasks{Tasks: []openapi.NewTask{
		{Ref: "c", Spec: "x"},
	}})
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, more.Body, more.StatusCode(), http.StatusForbidden))

	// A follow-up is the Run's coordinator's as a reopen is (issue #666); a Task not yet done takes none.
	note := openapi.NewFollowUp{Note: "add a test"}
	followUp, err := other.FollowUpTaskWithResponse(ctx, tasks.JSON201.Data[0].Id, note)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, followUp.Body, followUp.StatusCode(), http.StatusForbidden))

	followUp, err = laptop.FollowUpTaskWithResponse(ctx, tasks.JSON201.Data[0].Id, note)
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, followUp.Body, followUp.StatusCode(), http.StatusConflict))

	cancel, err = laptop.CancelTaskWithResponse(ctx, tasks.JSON201.Data[1].Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, cancel.StatusCode(), string(cancel.Body))
	assert.Equal(t, openapi.TaskStatusCanceled, cancel.JSON200.Status)

	canceled, err := owner.CancelRunWithResponse(ctx, run.Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, canceled.StatusCode(), string(canceled.Body))
	assert.Equal(t, openapi.RunStatusCanceled, canceled.JSON200.Status)

	ownerRun, err := w.svc.CreateRun(ctx, orchestration.NewRun{CreatedBy: "web", Objective: "legacy owner run"})
	require.NoError(t, err)
	assert.Empty(t, ownerRun.CoordinatorTokenID)

	finish, err := laptop.FinishRunWithResponse(ctx, ownerRun.ID)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, finish.Body, finish.StatusCode(), http.StatusForbidden))

	gone, err := laptop.FinishRunWithResponse(ctx, "run_missing")
	require.NoError(t, err)
	assert.Equal(t, openapi.NotFound, errorCode(t, gone.Body, gone.StatusCode(), http.StatusNotFound))
}

func TestCreatesWithAnIdempotencyKeyHappenOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()
	key := "run-1"

	first, err := c.CreateRunWithResponse(ctx, &openapi.CreateRunParams{IdempotencyKey: &key},
		openapi.NewRun{Objective: "one"})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, first.StatusCode())

	again, err := c.CreateRunWithResponse(ctx, &openapi.CreateRunParams{IdempotencyKey: &key},
		openapi.NewRun{Objective: "one"})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, again.StatusCode())
	assert.Equal(t, first.JSON201.Id, again.JSON201.Id)

	other, err := c.CreateRunWithResponse(ctx, &openapi.CreateRunParams{IdempotencyKey: &key},
		openapi.NewRun{Objective: "two"})
	require.NoError(t, err)
	assert.Equal(t, openapi.IdempotencyKeyConflict, errorCode(t, other.Body, other.StatusCode(), http.StatusConflict))

	runs, err := c.ListRunsWithResponse(ctx, nil)
	require.NoError(t, err)
	assert.Len(t, runs.JSON200.Data, 1)
}

func TestListRunsPages(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	for _, o := range []string{"one", "two", "three"} {
		w.createRun(c, o)
		time.Sleep(2 * time.Millisecond) // Runs are ordered by their creation time in milliseconds.
	}

	limit := 2
	first, err := c.ListRunsWithResponse(ctx, &openapi.ListRunsParams{Limit: &limit})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, first.StatusCode(), string(first.Body))
	assert.Equal(t, []string{"three", "two"}, objectives(first.JSON200.Data))
	require.NotNil(t, first.JSON200.NextCursor)

	second, err := c.ListRunsWithResponse(ctx, &openapi.ListRunsParams{Limit: &limit, Cursor: first.JSON200.NextCursor})
	require.NoError(t, err)
	assert.Equal(t, []string{"one"}, objectives(second.JSON200.Data))
	assert.Nil(t, second.JSON200.NextCursor)

	bad := "nonsense"
	resp, err := c.ListRunsWithResponse(ctx, &openapi.ListRunsParams{Cursor: &bad})
	require.NoError(t, err)
	assert.Equal(t, openapi.InvalidRequest, errorCode(t, resp.Body, resp.StatusCode(), http.StatusBadRequest))
}

// Scenario: a board asks for the work in flight. It gets every Task of an
// open Run, and a canceled Run's Tasks only while they are recent, with the
// same details as opening each Task and Run individually.
func TestListTasksFillsABoard(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	open := w.createRun(c, "open")
	closed := w.createRun(c, "closed")

	for _, r := range []openapi.Run{open, closed} {
		resp, err := c.CreateTasksWithResponse(ctx, r.Id, &openapi.CreateTasksParams{}, openapi.NewTasks{
			Tasks: []openapi.NewTask{{Ref: "a", Spec: r.Objective + " a"}, {Ref: "b", Spec: r.Objective + " b"}},
		})
		require.NoError(t, err)
		require.Equal(t, http.StatusCreated, resp.StatusCode(), string(resp.Body))
	}

	cancel, err := c.CancelRunWithResponse(ctx, closed.Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, cancel.StatusCode(), string(cancel.Body))

	// Interleave Runs in the page, and give two attempts and notes the same millisecond.
	w.exec(`
		UPDATE tasks SET updated_at = unixepoch() * 1000 + CASE spec
			WHEN 'open a' THEN 4 WHEN 'closed a' THEN 3 WHEN 'open b' THEN 2 ELSE 1 END;
		INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, created_at, updated_at)
			SELECT 'board-conversation', id, 'board-node', '/work', 'claude', 'gateway', 'open', 1, 1
			FROM tasks WHERE spec = 'open a';
		INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, created_at, updated_at)
			SELECT 'first-attempt', task_id, id, node_id, 'succeeded', 1, 1 FROM conversations
			UNION ALL
			SELECT 'retry-attempt', task_id, id, node_id, 'succeeded', 1, 1 FROM conversations;
		INSERT INTO task_follow_ups (id, task_id, note, asked_by, created_at)
			SELECT 'first-note', id, 'First note', 'owner', 1 FROM tasks WHERE spec = 'open a'
			UNION ALL
			SELECT 'second-note', id, 'Second note', 'coordinator', 1 FROM tasks WHERE spec = 'open a'
			UNION ALL
			SELECT 'earliest-note', id, 'Earliest note', 'owner', 0 FROM tasks WHERE spec = 'open a';
		INSERT INTO events (kind, run_id, task_id, payload, created_at)
			SELECT 'task.status', run_id, id, json_object('review', json_object('task_id', id)), 1
			FROM tasks WHERE spec IN ('open a', 'closed a');
		INSERT INTO events (kind, run_id, task_id, payload, created_at)
			SELECT 'dispatch.status', run_id, id, '{}', 1 FROM tasks WHERE spec = 'open a';
	`)

	board, err := c.ListTasksWithResponse(ctx, &openapi.ListTasksParams{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, board.StatusCode(), string(board.Body))
	require.Len(t, board.JSON200.Data, 4, "a canceled Run's Tasks show while they are recent")
	require.Len(t, board.JSON200.Runs, 2, "each Run once")
	for i, spec := range []string{"open a", "closed a", "open b", "closed b"} {
		task := board.JSON200.Data[i]
		assert.Equal(t, spec, task.Spec)
		detail, err := c.GetTaskWithResponse(ctx, task.Id)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, detail.StatusCode(), string(detail.Body))
		want := *detail.JSON200
		want.Usage = nil // Only the single-Task endpoint includes usage.
		assert.Equal(t, want, task)
	}
	first := board.JSON200.Data[0]
	require.NotNil(t, first.LatestDispatch)
	assert.Equal(t, "retry-attempt", first.LatestDispatch.Id)
	require.NotNil(t, first.FollowUps)
	require.Len(t, *first.FollowUps, 3)
	// Oldest first by created_at, then insertion order: the last row inserted has the oldest time.
	assert.Equal(t, "earliest-note", (*first.FollowUps)[0].Id)
	assert.Equal(t, "first-note", (*first.FollowUps)[1].Id)
	assert.Equal(t, "second-note", (*first.FollowUps)[2].Id)
	assert.Equal(t, []string{"open", "closed"}, objectives(board.JSON200.Runs))
	for _, run := range board.JSON200.Runs {
		detail, err := c.GetRunWithResponse(ctx, run.Id)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, detail.StatusCode(), string(detail.Body))
		assert.Equal(t, detail.JSON200.ReviewStall, run.ReviewStall)
	}
	require.NotNil(t, board.JSON200.Runs[0].ReviewStall)
	assert.Equal(t, first.Id, board.JSON200.Runs[0].ReviewStall.TaskId)
	assert.Nil(t, board.JSON200.Runs[1].ReviewStall)

	events, err := c.ListEventsWithResponse(ctx, &openapi.ListEventsParams{After: &board.JSON200.After})
	require.NoError(t, err)
	assert.Empty(t, events.JSON200.Data, "after is the newest event when the board was read")
	assert.Positive(t, board.JSON200.After)

	later := time.Now().Add(time.Hour)
	board, err = c.ListTasksWithResponse(ctx, &openapi.ListTasksParams{Since: &later})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, board.StatusCode(), string(board.Body))

	specs := []string{}
	for _, task := range board.JSON200.Data {
		specs = append(specs, task.Spec)
	}

	assert.ElementsMatch(t, []string{"open a", "open b"}, specs, "an open Run's Tasks always show")
	assert.Equal(t, []string{"open"}, objectives(board.JSON200.Runs))
}

// Scenario: a Run started from a chat names the chat's Bot wherever Runs are
// read: one Run, the list and the board; a Run without a chat names none.
func TestARunNamesItsChatsBot(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	created, err := c.CreateChatWithResponse(ctx, openapi.NewChat{})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	chat := created.JSON201

	resp, err := c.CreateRunWithResponse(ctx, nil, openapi.NewRun{Objective: "from chat", ChatId: &chat.Id})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, resp.StatusCode(), string(resp.Body))
	fromChat := *resp.JSON201
	assert.Equal(t, &chat.Bot, fromChat.Bot)

	alone, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "alone", CreatedBy: "web"})
	require.NoError(t, err)
	assert.Empty(t, alone.Bot)

	for _, r := range []openapi.Run{fromChat, toRun(alone)} {
		tasks, err := c.CreateTasksWithResponse(ctx, r.Id, nil,
			openapi.NewTasks{Tasks: []openapi.NewTask{{Ref: "a", Spec: "a"}}})
		require.NoError(t, err)
		require.Equal(t, http.StatusCreated, tasks.StatusCode(), string(tasks.Body))
	}

	one, err := c.GetRunWithResponse(ctx, fromChat.Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, one.StatusCode(), string(one.Body))
	assert.Equal(t, &chat.Bot, one.JSON200.Bot)

	list, err := c.ListRunsWithResponse(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, list.StatusCode(), string(list.Body))

	board, err := c.ListTasksWithResponse(ctx, &openapi.ListTasksParams{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, board.StatusCode(), string(board.Body))

	for name, runs := range map[string][]openapi.Run{"list": list.JSON200.Data, "board": board.JSON200.Runs} {
		bots := map[string]string{}
		for _, r := range runs {
			bots[r.Objective] = val(r.Bot)
		}

		assert.Equal(t, map[string]string{"from chat": chat.Bot, "alone": ""}, bots, name)
	}
}

// Scenario: a chat docks its own Runs and the questions their workers put
// to the owner (issue #314). Filtering by chat_id keeps that chat's Runs and
// questions and leaves out a Run made without a chat and another chat's.
func TestAChatListsItsRunsAndTheirQuestions(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	newChat := func() string {
		created, err := c.CreateChatWithResponse(ctx, openapi.NewChat{})
		require.NoError(t, err)
		require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))

		return created.JSON201.Id
	}
	chat, other := newChat(), newChat()

	resp, err := c.CreateRunWithResponse(ctx, nil, openapi.NewRun{Objective: "from chat", ChatId: &chat})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, resp.StatusCode(), string(resp.Body))
	fromChat := resp.JSON201
	alone, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "alone", CreatedBy: "web", Repo: "kl3inIT/demo"})
	require.NoError(t, err)

	// The Run without a chat asks first; then a Task of the chat's Run asks on the same machine.
	w.askFromAWorker(c, alone.ID, "alone asks", orchestration.AddressOwner)
	asked := w.askOnTheSameNode(c, fromChat.Id, "the chat's Run asks")

	runs, err := c.ListRunsWithResponse(ctx, &openapi.ListRunsParams{ChatId: &chat})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, runs.StatusCode(), string(runs.Body))
	assert.Equal(t, []string{"from chat"}, objectives(runs.JSON200.Data))

	none, err := c.ListRunsWithResponse(ctx, &openapi.ListRunsParams{ChatId: &other})
	require.NoError(t, err)
	assert.Empty(t, none.JSON200.Data, "another chat has no Runs")

	owner, open := openapi.AddresseeOwner, openapi.QuestionStatusOpen
	qs, err := c.ListQuestionsWithResponse(ctx, &openapi.ListQuestionsParams{
		ChatId: &chat, Status: &open, AddressedTo: &owner,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, qs.StatusCode(), string(qs.Body))
	require.Len(t, qs.JSON200.Data, 1)
	assert.Equal(t, asked, qs.JSON200.Data[0].Id)
	assert.Equal(t, fromChat.Id, qs.JSON200.Data[0].RunId)

	all, err := c.ListQuestionsWithResponse(ctx, &openapi.ListQuestionsParams{Status: &open})
	require.NoError(t, err)
	assert.Len(t, all.JSON200.Data, 2, "without chat_id every open question is listed")

	elsewhere, err := c.ListQuestionsWithResponse(ctx, &openapi.ListQuestionsParams{ChatId: &other})
	require.NoError(t, err)
	assert.Empty(t, elsewhere.JSON200.Data)

	_, err = c.AnswerQuestionWithResponse(ctx, asked, openapi.Answer{Text: ptr("yes")})
	require.NoError(t, err)

	still, err := c.ListQuestionsWithResponse(ctx, &openapi.ListQuestionsParams{ChatId: &chat, Status: &open})
	require.NoError(t, err)
	assert.Empty(t, still.JSON200.Data, "an answered question leaves the chat's open ones")
}

func objectives(runs []openapi.Run) []string {
	out := make([]string, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.Objective)
	}

	return out
}

// Scenario: a worker asks its coordinator. The coordinator of the Run sees
// it, answers it, and the next one it forwards to the owner; another
// coordinator can do neither.
func TestTheRunsCoordinatorAnswersAndForwards(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	laptop, _ := w.token("laptop", bearertoken.Coordinator)
	w.srv.WithRunCoordinator("laptop")
	other, _ := w.token("other", bearertoken.Coordinator)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	run := w.createRun(laptop, "add a health page")
	first := w.askFromAWorker(laptop, run.Id, "which port?", orchestration.AddressCoordinator)

	coord := openapi.AddresseeCoordinator
	open := openapi.QuestionStatusOpen
	list, err := laptop.ListQuestionsWithResponse(ctx, &openapi.ListQuestionsParams{AddressedTo: &coord, Status: &open})
	require.NoError(t, err)
	require.Len(t, list.JSON200.Data, 1)
	assert.Equal(t, "which port?", list.JSON200.Data[0].Text)

	denied, err := other.AnswerQuestionWithResponse(ctx, first, openapi.Answer{Text: ptr("80")})
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, denied.Body, denied.StatusCode(), http.StatusForbidden))

	answered, err := laptop.AnswerQuestionWithResponse(ctx, first, openapi.Answer{Text: ptr("8080")})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, answered.StatusCode(), string(answered.Body))
	assert.Equal(t, openapi.QuestionStatusAnswered, answered.JSON200.Status)
	assert.Equal(t, openapi.AddresseeCoordinator, val(answered.JSON200.AnsweredBy))

	second := w.askAgain(first, "may I drop the old table?")

	fwd, err := laptop.ForwardQuestionWithResponse(ctx, second)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, fwd.StatusCode(), string(fwd.Body))
	assert.Equal(t, openapi.AddresseeOwner, fwd.JSON200.AddressedTo)

	notTheirs, err := laptop.AnswerQuestionWithResponse(ctx, second, openapi.Answer{Text: ptr("yes")})
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, notTheirs.Body, notTheirs.StatusCode(), http.StatusConflict),
		"a question for the owner is not the coordinator's to answer")

	byOwner, err := owner.AnswerQuestionWithResponse(ctx, second, openapi.Answer{Text: ptr("no")})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, byOwner.StatusCode(), string(byOwner.Body))
	assert.Equal(t, openapi.AddresseeOwner, val(byOwner.JSON200.AnsweredBy))
}

// worker is a Dispatch a test drives through the orchestration core's node calls.
type worker struct {
	call orchestration.NodeCall
	n    int
}

// askFromAWorker puts one Task of the Run on a node and has its worker ask a question.
func (w *world) askFromAWorker(c *openapi.ClientWithResponses, runID, text string, to orchestration.Addressee) string {
	w.t.Helper()
	ctx := w.t.Context()

	node, _, err := w.svc.AddNode(ctx, "box", 0)
	require.NoError(w.t, err)
	require.NoError(w.t, w.svc.NodeHello(ctx, node.ID, orchestration.Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []orchestration.RuntimeInfo{{Runtime: "claude"}},
		System: orchestration.SystemInfo{CPUs: 8, MemoryBytes: 16 << 30}, // its size, which every hello says (issue #731)
	}))
	// The starting profiles run under the Claude subscription, served under an account the control plane keeps.
	_, err = w.svc.AddTokenAccount(ctx, "claude", "personal", func(id string) string { return "vault:" + id })
	require.NoError(w.t, err)

	tasks, err := c.CreateTasksWithResponse(ctx, runID, nil, openapi.NewTasks{Tasks: []openapi.NewTask{
		{Ref: "a", Spec: "work"},
	}})
	require.NoError(w.t, err)
	require.Equal(w.t, http.StatusCreated, tasks.StatusCode(), string(tasks.Body))

	scheduled, err := w.svc.Schedule(ctx)
	require.NoError(w.t, err)
	require.Len(w.t, scheduled.Created, 1)

	wk := &worker{call: orchestration.NodeCall{NodeID: node.ID, DispatchID: scheduled.Created[0]}}
	accepted, err := w.svc.AcceptDispatch(ctx, wk.next())
	require.NoError(w.t, err)

	wk.call.Epoch = accepted.Epoch
	require.NoError(w.t, w.svc.ReportStarted(ctx, wk.next(), "pid:1@1", "sess_1"))

	id, err := w.svc.AskQuestion(ctx, wk.next(), orchestration.Ask{Text: text, To: to})
	require.NoError(w.t, err)

	w.workers[id] = wk

	return id
}

// askOnTheSameNode puts one Task of the Run on the node askFromAWorker set up and has its worker ask the owner.
func (w *world) askOnTheSameNode(c *openapi.ClientWithResponses, runID, text string) string {
	w.t.Helper()
	ctx := w.t.Context()

	var nodeID string
	for _, wk := range w.workers {
		nodeID = wk.call.NodeID
	}

	require.NotEmpty(w.t, nodeID, "askFromAWorker sets up the node first")

	tasks, err := c.CreateTasksWithResponse(ctx, runID, nil, openapi.NewTasks{Tasks: []openapi.NewTask{
		{Ref: "a", Spec: "work"},
	}})
	require.NoError(w.t, err)
	require.Equal(w.t, http.StatusCreated, tasks.StatusCode(), string(tasks.Body))

	scheduled, err := w.svc.Schedule(ctx)
	require.NoError(w.t, err)
	require.Len(w.t, scheduled.Created, 1)

	wk := &worker{call: orchestration.NodeCall{NodeID: nodeID, DispatchID: scheduled.Created[0]}}
	accepted, err := w.svc.AcceptDispatch(ctx, wk.next())
	require.NoError(w.t, err)

	wk.call.Epoch = accepted.Epoch
	require.NoError(w.t, w.svc.ReportStarted(ctx, wk.next(), "pid:2@1", "sess_2"))

	id, err := w.svc.AskQuestion(ctx, wk.next(), orchestration.Ask{Text: text, To: orchestration.AddressOwner})
	require.NoError(w.t, err)

	w.workers[id] = wk

	return id
}

// askAgain has the worker that asked previous ask another question, once the answer reached it.
func (w *world) askAgain(previous, text string) string {
	w.t.Helper()
	ctx := w.t.Context()
	wk := w.workers[previous]

	require.NoError(w.t, w.svc.AckAnswer(ctx, wk.next(), previous))

	id, err := w.svc.AskQuestion(ctx, wk.next(), orchestration.Ask{Text: text, To: orchestration.AddressCoordinator})
	require.NoError(w.t, err)

	w.workers[id] = wk

	return id
}

func (wk *worker) next() orchestration.NodeCall {
	wk.n++
	c := wk.call
	c.RequestID = "req_" + c.DispatchID + "_" + strconv.Itoa(wk.n)

	return c
}

// A waiting read returns as soon as an event follows the cursor, and an
// empty page when none comes in time.
func TestListEventsWaitsForTheNextEvent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	page, err := c.ListEventsWithResponse(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, page.StatusCode())
	assert.Empty(t, page.JSON200.Data)

	waitOne := 1
	start := time.Now()
	empty, err := c.ListEventsWithResponse(ctx, &openapi.ListEventsParams{Wait: &waitOne})
	require.NoError(t, err)
	assert.Empty(t, empty.JSON200.Data)
	assert.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond)

	waitLong := 30
	done := make(chan *openapi.ListEventsResponse, 1)

	go func() {
		resp, err := c.ListEventsWithResponse(context.WithoutCancel(ctx), &openapi.ListEventsParams{Wait: &waitLong})
		assert.NoError(t, err)
		done <- resp
	}()

	time.Sleep(100 * time.Millisecond)
	run := w.createRun(c, "wake the reader")

	select {
	case resp := <-done:
		require.Len(t, resp.JSON200.Data, 1)
		assert.Equal(t, "run.created", resp.JSON200.Data[0].Kind)
		assert.Equal(t, run.Id, val(resp.JSON200.Data[0].RunId))
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not end when an event came")
	}
}

// Scenario: the owner opens a running worker's Task on the web. The page
// reads the transcript's newest items, then waits for the next one, which comes
// as soon as the node sends it; the board's Task says what the worker does.
func TestAWorkersTranscriptIsReadAndFollowed(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()
	run := w.createRun(c, "add a login")
	wk := w.workers[w.askFromAWorker(c, run.Id, "which port?", orchestration.AddressOwner)]
	node, dispatch := wk.call.NodeID, wk.call.DispatchID

	_, err := w.svc.AddItems(ctx, node, dispatch, []orchestration.Item{
		{Seq: 1, Kind: orchestration.ItemMessage, Text: "Reading the server."},
		{
			Seq: 2, Kind: orchestration.ItemToolCall, CallID: "call_1", Tool: "Read",
			Input: json.RawMessage(`{"file_path":"server.go"}`),
		},
		{Seq: 3, Kind: orchestration.ItemToolResult, CallID: "call_1", Text: "package main", Failed: true},
	})
	require.NoError(t, err)

	two, before := 2, int64(4)
	newest, err := c.ListDispatchItemsWithResponse(ctx, dispatch,
		&openapi.ListDispatchItemsParams{Before: &before, Limit: &two})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, newest.StatusCode(), string(newest.Body))
	require.Len(t, newest.JSON200.Data, 2)
	assert.True(t, newest.JSON200.HasMore)

	call, result := newest.JSON200.Data[0], newest.JSON200.Data[1]
	assert.Equal(t, int64(2), call.Seq)
	assert.Equal(t, openapi.TranscriptItemKind("tool_call"), call.Kind)
	assert.Equal(t, "Read", val(call.Tool))
	assert.Equal(t, map[string]any{"file_path": "server.go"}, val(call.Input))
	assert.Equal(t, "call_1", val(result.CallId))
	assert.True(t, val(result.Failed))
	assert.Equal(t, "package main", val(result.Text))

	after, waitLong := int64(3), 30
	done := make(chan *openapi.ListDispatchItemsResponse, 1)

	go func() {
		resp, err := c.ListDispatchItemsWithResponse(context.WithoutCancel(ctx), dispatch,
			&openapi.ListDispatchItemsParams{After: &after, Wait: &waitLong})
		assert.NoError(t, err)
		done <- resp
	}()

	time.Sleep(100 * time.Millisecond)

	_, err = w.svc.AddItems(ctx, node, dispatch, []orchestration.Item{
		{
			Seq: 4, Kind: orchestration.ItemToolCall, CallID: "call_2", Tool: "Bash",
			Input: json.RawMessage(`{"command":"go test ./..."}`),
		},
	})
	require.NoError(t, err)

	select {
	case resp := <-done:
		require.Len(t, resp.JSON200.Data, 1)
		assert.Equal(t, int64(4), resp.JSON200.Data[0].Seq)
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not end when an item came")
	}

	board, err := c.ListTasksWithResponse(ctx, nil)
	require.NoError(t, err)
	require.Len(t, board.JSON200.Data, 1)
	assert.Equal(t, "Bash: go test ./...", val(board.JSON200.Data[0].LatestDispatch.Activity))

	missing, err := c.ListDispatchItemsWithResponse(ctx, "dsp_missing", nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())

	// The transcript holds what the worker's tools printed: a coordinator reads only its own Runs'.
	stranger, _ := w.token("laptop", bearertoken.Coordinator)
	refused, err := stranger.ListDispatchItemsWithResponse(ctx, dispatch, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode(), string(refused.Body))
}

// The stream sends the events after Last-Event-ID, then new ones as they
// are committed, with heartbeats in between; it ends when the server stops.
func TestStreamEventsResumesAndFollows(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	first := w.createRun(c, "one")
	w.createRun(c, "two")

	page, err := c.ListEventsWithResponse(ctx, nil)
	require.NoError(t, err)
	require.Len(t, page.JSON200.Data, 2)

	secret := bearerOf(t, w, "stream")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+BasePath+"/events/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Last-Event-ID", "1")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	lines := make(chan string, 100)

	go func() {
		defer close(lines)

		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	next := func(want string) string {
		t.Helper()

		for {
			select {
			case l, ok := <-lines:
				require.True(t, ok, "the stream ended before %q", want)

				if strings.HasPrefix(l, want) {
					return l
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %q in time", want)
			}
		}
	}

	assert.Equal(t, "id: 2", next("id: "), "the stream resumes after Last-Event-ID")
	assert.Equal(t, "event: run.created", next("event: "))
	next(": heartbeat")

	third := w.createRun(c, "three")
	assert.Equal(t, "id: 3", next("id: "))
	assert.Contains(t, next("data: "), third.Id)
	assert.NotEqual(t, first.Id, third.Id)

	close(w.stop)

	for range lines {
		// Drain until the server ends the stream.
	}
}

func bearerOf(t *testing.T, w *world, name string) string {
	t.Helper()

	_, secret, err := w.svc.AddToken(t.Context(), name, bearertoken.Owner)
	require.NoError(t, err)

	return secret
}

// Scenario: a coordinator reads the profiles, providers and models to choose
// from, but only the owner changes them. Applying the same source twice
// makes one version; a name that differs from the path is refused.
func TestOnlyTheOwnerChangesRoleRouting(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	coordinator, _ := w.token("coordinator", bearertoken.Coordinator)
	owner, _ := w.token("owner", bearertoken.Owner)
	ctx := t.Context()
	routing, err := coordinator.GetRoleRoutingWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, routing.StatusCode())
	assert.Contains(t, routing.JSON200.Source, "architect:")
	put, err := coordinator.PutRoleRoutingWithResponse(ctx, *routing.JSON200)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, put.StatusCode())
	bad, err := owner.PutRoleRoutingWithResponse(ctx, openapi.Source{Source: "not-a-role: {}"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bad.StatusCode())
	metrics, err := owner.GetRoleMetricsWithResponse(ctx, &openapi.GetRoleMetricsParams{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, metrics.StatusCode())
	assert.Empty(t, *metrics.JSON200)
}

func TestOnlyTheOwnerChangesProfiles(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	laptop, _ := w.token("laptop", bearertoken.Coordinator)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	list, err := laptop.ListProfilesWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, list.StatusCode())
	assert.Len(t, list.JSON200.Data, 3)

	// Each worker's profile says whether a worker can start now: the starting set runs Claude Code through the
	// seeded model gateway (issues #381, #462), and no node has Claude Code yet.
	for _, p := range list.JSON200.Data {
		if p.Runtime == "pi" {
			assert.Nil(t, p.Available, p.Name)

			continue
		}

		require.NotNil(t, p.Available, p.Name)
		assert.False(t, *p.Available, p.Name)
		require.NotNil(t, p.UnavailableReason, p.Name)
		assert.Equal(t, openapi.ProfileUnavailableReasonNoNode, *p.UnavailableReason, p.Name)
	}

	models, err := laptop.ListModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, models.StatusCode())
	assert.NotEmpty(t, models.JSON200.Data)

	body := openapi.Source{Source: "name: reviewer\ndescription: d\nruntime: claude\n" +
		"model: {provider: claude-subscription, name: claude-opus-5-5, effort: max}\n" +
		"fallbacks: [claude-subscription/claude-sonnet-5-5]\ninstruction: Review the change.\n"}

	refused, err := laptop.ApplyProfileWithResponse(ctx, "reviewer", body)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, refused.Body, refused.StatusCode(), http.StatusForbidden))

	created, err := owner.ApplyProfileWithResponse(ctx, "reviewer", body)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	assert.Equal(t, 8, created.JSON201.Version)
	assert.Equal(t, []string{"claude-subscription/claude-sonnet-5-5"}, created.JSON201.Fallbacks,
		"a profile's fallbacks are models, as a Bot's (issue #1336)")
	assert.Equal(t, "Review the change.", created.JSON201.Instructions, "instruction, its name until 2026-11-28, is read")
	assert.Equal(t, "Review the change.", val(created.JSON201.Instruction), "and given for one release")

	same, err := owner.ApplyProfileWithResponse(ctx, "reviewer", body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, same.StatusCode())
	assert.Equal(t, created.JSON201.VersionId, same.JSON200.VersionId)

	wrong, err := owner.ApplyProfileWithResponse(ctx, "explorer", body)
	require.NoError(t, err)
	assert.Equal(t, openapi.InvalidRequest, errorCode(t, wrong.Body, wrong.StatusCode(), http.StatusBadRequest))

	// Only the owner deletes a profile (issue #485).
	notOwner, err := laptop.DeleteProfileWithResponse(ctx, "explorer")
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, notOwner.Body, notOwner.StatusCode(), http.StatusForbidden))

	deleted, err := owner.DeleteProfileWithResponse(ctx, "reviewer")
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, deleted.StatusCode(), string(deleted.Body))

	gone, err := laptop.GetProfileWithResponse(ctx, "reviewer")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, gone.StatusCode())

	provider, err := laptop.ApplyProviderWithResponse(ctx, "router",
		openapi.Source{Source: "name: router\nkind: openai_compatible\nmodels: [m1]\n"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, provider.StatusCode())

	// Removing a provider is the owner's too (issue #610).
	made, err := owner.ApplyProviderWithResponse(ctx, "spare",
		openapi.Source{Source: "name: spare\nkind: openai_compatible\napi_key_ref: K\nmodels: [m1]\n"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, made.StatusCode(), string(made.Body))

	notOwnerRm, err := laptop.DeleteProviderWithResponse(ctx, "spare")
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, notOwnerRm.StatusCode())

	removed, err := owner.DeleteProviderWithResponse(ctx, "spare")
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, removed.StatusCode(), string(removed.Body))
}

// fakeCoordinator says pi runs and is never working; a test sends live
// frames on live and reads which chats were stopped.
type fakeCoordinator struct {
	live    chan coordinator.Frame
	aborted atomic.Value
	// compacted is the chat last compacted; while busy, a compaction is refused as pi works.
	compacted atomic.Value
	busy      atomic.Bool
	// keys are the gateway keys of the chats a pi runs for.
	keys sync.Map
	// working is the chat pi works in; stopped is the chat whose pi was last stopped, and stops every chat whose
	// pi was stopped, in order.
	working atomic.Value
	stopped atomic.Value
	stopsMu sync.Mutex
	stops   []string
}

func (f *fakeCoordinator) Key(chatID string) (string, bool) {
	key, _ := f.keys.Load(chatID)
	secret, ok := key.(string)

	return secret, ok
}

func (*fakeCoordinator) Enabled() bool { return true }
func (f *fakeCoordinator) Working(chatID string) bool {
	working, _ := f.working.Load().(string)

	return working != "" && working == chatID
}

func (f *fakeCoordinator) Stop(chatID string) {
	f.stopped.Store(chatID)
	f.stopsMu.Lock()
	f.stops = append(f.stops, chatID)
	f.stopsMu.Unlock()
}

func (f *fakeCoordinator) Watch(_ string) (<-chan coordinator.Frame, func()) {
	return f.live, func() {}
}

func (f *fakeCoordinator) Abort(_ context.Context, chatID string) error {
	f.aborted.Store(chatID)

	return nil
}

func (f *fakeCoordinator) Compact(_ context.Context, chatID string) error {
	if f.busy.Load() {
		return orchestration.ErrConflict
	}

	f.compacted.Store(chatID)

	return nil
}

// Scenario: the context meter (issue #384). A chat carries pi's last report of its context window, without tokens
// right after a compaction, and the reserve its pi keeps free, the one pi's settings give it (#1009); the owner, and only the owner, compacts a chat, and a chat whose pi works is refused.
func TestTheOwnerCompactsAChat(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)
	ctx := t.Context()

	created, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	id := created.JSON201.Id
	assert.Nil(t, created.JSON201.ContextUsage, "no meter before pi reported")

	tokens, percent := int64(51200), 40.0
	require.NoError(t, w.svc.SetChatContextUsage(ctx, id, orchestration.ContextUsage{
		Tokens: &tokens, Window: 128000, Percent: &percent,
	}))

	got, err := owner.GetChatWithResponse(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.JSON200.ContextUsage)
	assert.Equal(t, openapi.ChatContextUsage{
		ContextWindow: 128000, ReserveTokens: 19200, Tokens: &tokens, Percent: &percent,
	}, *got.JSON200.ContextUsage, "the reserve is 15% of the window, what pi's settings give it (#1009)")

	compacted, err := owner.CompactChatWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, compacted.StatusCode(), string(compacted.Body))
	assert.Equal(t, id, w.pi.compacted.Load())

	require.NoError(t, w.svc.SetChatContextUsage(ctx, id, orchestration.ContextUsage{Window: 128000}))

	got, err = owner.GetChatWithResponse(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.JSON200.ContextUsage)
	assert.Nil(t, got.JSON200.ContextUsage.Tokens, "unknown until pi's next answer")
	assert.Nil(t, got.JSON200.ContextUsage.Percent)

	require.NoError(t, w.svc.SetChatContextUsage(ctx, id, orchestration.ContextUsage{Window: 1000000}))

	got, err = owner.GetChatWithResponse(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.JSON200.ContextUsage)
	assert.Equal(t, int64(800000), got.JSON200.ContextUsage.ReserveTokens, "pi compacts a 1M window at 200,000")

	require.NoError(t, w.svc.SetChatContextUsage(ctx, id, orchestration.ContextUsage{Window: 64000}))

	got, err = owner.GetChatWithResponse(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.JSON200.ContextUsage)
	assert.Equal(t, int64(16384), got.JSON200.ContextUsage.ReserveTokens, "a small window keeps pi's floor")

	w.pi.busy.Store(true)

	busy, err := owner.CompactChatWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, busy.StatusCode())

	forbidden, err := pi.CompactChatWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, forbidden.StatusCode())

	missing, err := owner.CompactChatWithResponse(ctx, "cht_none")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}

// Scenario: the owner chats with pi from the web. Only the owner's token
// reads or writes chats; a message read with wait arrives as it is kept; a
// Run created from the chat records it.
func TestOnlyTheOwnerChats(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	pi, piToken := w.token("pi", bearertoken.Coordinator)
	w.srv.WithRunCoordinator(piToken.Name)
	ctx := t.Context()

	created, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	chat := created.JSON201
	assert.True(t, chat.Coordinator)
	assert.False(t, chat.Working)

	refused, err := pi.ListChatsWithResponse(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode(), "a coordinator token does not read the owner's chats")

	sent, err := owner.SendChatMessageWithResponse(ctx, chat.Id, openapi.NewChatMessage{Text: "add a health page"})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, sent.StatusCode())
	assert.Equal(t, openapi.ChatRoleOwner, sent.JSON201.Role)
	assert.Nil(t, sent.JSON201.DeliveredAt)

	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = w.svc.AddChatMessage(context.WithoutCancel(ctx), chat.Id, orchestration.ChatCoordinator, "On it.")
	}()

	wait := 5
	after := sent.JSON201.Seq

	page, err := owner.ListChatMessagesWithResponse(ctx, chat.Id,
		&openapi.ListChatMessagesParams{After: &after, Wait: &wait})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, page.StatusCode())
	require.Len(t, page.JSON200.Data, 1, "the wait returns the reply as it is kept")
	assert.Equal(t, "On it.", page.JSON200.Data[0].Text)
	assert.Equal(t, page.JSON200.Data[0].Seq, page.JSON200.NextAfter)

	run, err := pi.CreateRunWithResponse(ctx, nil, openapi.NewRun{Objective: "health page", ChatId: &chat.Id})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, run.StatusCode(), string(run.Body))
	assert.Equal(t, chat.Id, val(run.JSON201.ChatId))

	unknown := "cht_none"
	missing, err := pi.CreateRunWithResponse(ctx, nil, openapi.NewRun{Objective: "x", ChatId: &unknown})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}

// Scenario: the owner chooses a chat's model and effort (issue #369): on the New chat page, then in the composer.
// The chat says only what it chose; a refused choice is the server's words; only the owner chooses.
func TestTheOwnerChoosesAChatsModel(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)
	ctx := t.Context()

	_, err := w.svc.Profiles().ApplyProvider(ctx, "", "name: gateway\nkind: openai_compatible\n"+
		"base_url: http://127.0.0.1:8080/v1\napi_key_ref: file:gateway.key\nmodels: [gpt-sol, gpt-luna]\n")
	require.NoError(t, err)

	sol, high, gateway := "gpt-sol", "high", "gateway"
	bare, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{Model: &sol})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bare.StatusCode(), "a model names its provider (issue #1002)")

	created, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{Provider: &gateway, Model: &sol, Effort: &high})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	assert.Equal(t, []string{"gateway", "gpt-sol", "high"},
		[]string{val(created.JSON201.Provider), val(created.JSON201.Model), val(created.JSON201.Effort)})

	id := created.JSON201.Id
	luna := "gpt-luna"

	changed, err := owner.UpdateChatWithResponse(ctx, id, openapi.ChatChange{Provider: &gateway, Model: &luna})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, changed.StatusCode(), string(changed.Body))
	assert.Equal(t, "gpt-luna", val(changed.JSON200.Model))
	assert.Equal(t, "high", val(changed.JSON200.Effort), "a field left out stays")

	empty := ""
	changed, err = owner.UpdateChatWithResponse(ctx, id, openapi.ChatChange{Model: &empty, Effort: &empty})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, changed.StatusCode(), string(changed.Body))
	assert.Nil(t, changed.JSON200.Model, "the Bot's model again")
	assert.Nil(t, changed.JSON200.Effort)

	huge := "huge"
	refused, err := owner.UpdateChatWithResponse(ctx, id, openapi.ChatChange{Effort: &huge})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, refused.StatusCode())
	assert.Contains(t, string(refused.Body), "unknown effort")

	forbidden, err := pi.UpdateChatWithResponse(ctx, id, openapi.ChatChange{Model: &luna})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, forbidden.StatusCode())
}

// Scenario: the owner sends a message with files uploaded into the Bot's folder (issue #343). The answer and the
// chat's messages carry them; a message of files alone is taken, a path outside the chat's attachments folder is
// refused in the server's words, and a message with neither text nor files is refused.
func TestAMessageCarriesItsAttachments(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	created, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	chat := created.JSON201.Id

	png := "image/png"
	files := []openapi.ChatAttachment{
		{Name: "shot.png", Path: "attachments/" + chat + "/shot.png", Size: 42, Type: &png},
		{Name: "notes.txt", Path: "attachments/" + chat + "/notes (2).txt", Size: 7},
	}

	sent, err := owner.SendChatMessageWithResponse(ctx, chat, openapi.NewChatMessage{Text: "", Attachments: &files})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, sent.StatusCode(), string(sent.Body))
	assert.Equal(t, files, val(sent.JSON201.Attachments))

	page, err := owner.ListChatMessagesWithResponse(ctx, chat, &openapi.ListChatMessagesParams{})
	require.NoError(t, err)
	require.Len(t, page.JSON200.Data, 1)
	assert.Equal(t, files, val(page.JSON200.Data[0].Attachments))

	elsewhere := []openapi.ChatAttachment{{Name: "x", Path: "../../etc/passwd", Size: 1}}
	refused, err := owner.SendChatMessageWithResponse(ctx, chat,
		openapi.NewChatMessage{Text: "look", Attachments: &elsewhere})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, refused.StatusCode())
	assert.Contains(t, refused.JSONDefault.Message, "attachments/"+chat)

	empty, err := owner.SendChatMessageWithResponse(ctx, chat, openapi.NewChatMessage{Text: " "})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, empty.StatusCode())
}

// Scenario: the New chat page chose its chat's id when it opened (issue #357) and starts the chat under it. A
// malformed id is refused, and so is an id taken, in words that say so; without an id the server makes one.
func TestAChatIsMadeUnderTheIDItsPageChose(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	made, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name:      "vmap",
		AgentSpec: orchestration.AgentSpec{Instructions: "You answer about VMAP."},
	})
	require.NoError(t, err)

	id := "cht_k3xq2m7ab4cdefghijklmnopqr"
	created, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{Id: &id, Bot: ptr(made.ID)})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	assert.Equal(t, id, created.JSON201.Id)
	assert.Equal(t, made.ID, created.JSON201.Bot)

	taken, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{Id: &id})
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, taken.StatusCode())
	assert.Contains(t, taken.JSONDefault.Message, id+" exists")

	for _, bad := range []string{"cht_short", "run_k3xq2m7ab4cdefghijklmnopqr", "cht_K3XQ2M7AB4CDEFGHIJKLMNOPQR",
		"cht_k3xq2m7ab4cdefghijklmnop1r"} {
		malformed, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{Id: &bad})
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, malformed.StatusCode(), bad)
	}

	fresh, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, fresh.StatusCode(), string(fresh.Body))
	assert.NotEqual(t, id, fresh.JSON201.Id)
}

// piToken is the token of a pi running for the chat as the Bot (issue #260),
// made under the coordinator token named coordinator.
func (w *world) piToken(coordinator, chat, bot string) *openapi.ClientWithResponses {
	w.t.Helper()

	secret, err := w.svc.AddBotToken(w.t.Context(), coordinator, chat, bot)
	require.NoError(w.t, err)

	return w.client(secret)
}

// Scenario: pi asks for the key it calls the model gateway with (issue #204).
// With its own token (issue #260) it gets the key of the chat it runs for,
// never kept by a cache; a chat no pi runs for has none. The coordinator
// token pi's runs belong to, another coordinator, which reads the chat's id
// on a Run, the owner and another chat's pi get nothing.
func TestPiReadsItsChatsGatewayKey(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	shared, _ := w.token("pi-coordinator", bearertoken.Coordinator)
	ctx := t.Context()

	created, err := owner.CreateChatWithResponse(ctx, openapi.NewChat{})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	chat := created.JSON201.Id

	another, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	pi := w.piToken("pi-coordinator", chat, orchestration.DefaultBotID)

	none, err := pi.GetChatGatewayKeyWithResponse(ctx, chat)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, none.StatusCode(), "no pi runs for the chat")

	w.pi.keys.Store(chat, "hyp_gateway_v1_of_this_pi")

	got, err := pi.GetChatGatewayKeyWithResponse(ctx, chat)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, got.StatusCode(), string(got.Body))
	assert.Equal(t, "hyp_gateway_v1_of_this_pi", got.JSON200.Key)
	assert.Equal(t, "no-store", got.HTTPResponse.Header.Get("Cache-Control"))

	w.pi.keys.Store(another.ID, "hyp_gateway_v1_of_another_pi")

	other, err := pi.GetChatGatewayKeyWithResponse(ctx, another.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, other.StatusCode())
	assert.NotContains(t, string(other.Body), "hyp_gateway_v1_of_another_pi")

	laptop, _ := w.token("laptop", bearertoken.Coordinator)
	anotherPi := w.piToken("pi-coordinator", another.ID, orchestration.DefaultBotID)

	for name, client := range map[string]*openapi.ClientWithResponses{
		"pi's coordinator token": shared, "another coordinator": laptop, "the owner": owner,
		"another chat's pi": anotherPi,
	} {
		refused, err := client.GetChatGatewayKeyWithResponse(ctx, chat)
		require.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, refused.StatusCode(), name)
		assert.NotContains(t, string(refused.Body), "hyp_gateway_v1_of_this_pi", name)
	}
}

// Scenario: two Bots each answer a chat with their own pi (issue #260). A
// pi's token creates Runs in its own chat only, as its coordinator token's,
// changes only its chat's Runs, and reads and changes only its own Bot. Once
// its pi has ended the token is refused.
func TestAPisTokenActsInItsChatAndAsItsBotOnly(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, shared := w.token("pi-coordinator", bearertoken.Coordinator)
	ctx := t.Context()

	made, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name:      "vmap",
		AgentSpec: orchestration.AgentSpec{Instructions: "You answer about VMAP."},
	})
	require.NoError(t, err)

	mine, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	theirs, err := w.svc.CreateChat(ctx, made.ID, "")
	require.NoError(t, err)

	secret, err := w.svc.AddBotToken(ctx, "pi-coordinator", mine.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	pi := w.client(secret)
	vmap := w.piToken("pi-coordinator", theirs.ID, made.ID)

	named, err := pi.CreateRunWithResponse(ctx, nil, openapi.NewRun{Objective: "x", ChatId: &theirs.ID})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, named.StatusCode(), "a Run in another chat")

	run, err := pi.CreateRunWithResponse(ctx, nil, openapi.NewRun{Objective: "health page"})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, run.StatusCode(), string(run.Body))
	assert.Equal(t, mine.ID, val(run.JSON201.ChatId), "a Run that names no chat is the token's chat's")
	assert.Equal(t, shared.ID, val(run.JSON201.CoordinatorTokenId), "the next pi of the chat goes on with it")

	theirRun, err := vmap.CreateRunWithResponse(ctx, nil, openapi.NewRun{Objective: "map tiles"})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, theirRun.StatusCode(), string(theirRun.Body))

	refused, err := pi.CancelRunWithResponse(ctx, theirRun.JSON201.Id)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode(), "another chat's Run")

	canceled, err := pi.CancelRunWithResponse(ctx, run.JSON201.Id)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, canceled.StatusCode(), string(canceled.Body))

	_, err = w.svc.SetBotMemory(ctx, orchestration.DefaultBotID, "The owner is in Hanoi.")
	require.NoError(t, err)

	other, err := vmap.GetBotWithResponse(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, other.StatusCode())
	assert.NotContains(t, string(other.Body), "The owner is in Hanoi.")

	listed, err := vmap.ListBotsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode())
	require.Len(t, listed.JSON200.Data, 1, "a pi is shown its own Bot")
	assert.Equal(t, made.ID, listed.JSON200.Data[0].Id)

	// The Bot coordinator manages the Bots (issue #169): it reads every one, as the owner's CLI does first.
	_, err = w.svc.SetBotMemory(ctx, made.ID, "Linh leads the maps team.")
	require.NoError(t, err)

	managed, err := pi.ListBotsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, managed.StatusCode())
	assert.Len(t, managed.JSON200.Data, 2)
	assert.Contains(t, string(managed.Body), "Linh leads", "the coordinator reads every Bot whole (owner, 2026-11-13)")

	vmapBot, err := pi.GetBotWithResponse(ctx, made.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, vmapBot.StatusCode())
	assert.Equal(t, "You answer about VMAP.", vmapBot.JSON200.Instructions)
	assert.Equal(t, "Linh leads the maps team.", vmapBot.JSON200.Memory)

	skills, err := pi.ListBotSkillsWithResponse(ctx, made.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, skills.StatusCode())

	note := "The owner likes short answers."
	change := openapi.MemoryChange{Kind: openapi.Add, Text: &note}

	theirMemory, err := pi.ChangeBotMemoryWithResponse(ctx, made.ID, change)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, theirMemory.StatusCode())

	ownMemory, err := pi.ChangeBotMemoryWithResponse(ctx, orchestration.DefaultBotID, change)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, ownMemory.StatusCode(), string(ownMemory.Body))

	me, err := pi.GetMeWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, me.StatusCode())
	assert.Equal(t, openapi.TokenKind(bearertoken.Bot), me.JSON200.Kind)

	w.svc.RevokeBotToken(secret)

	ended, err := pi.GetMeWithResponse(ctx)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, ended.StatusCode(), "the token ends with its pi")
}

// Scenario: the web opens a chat while pi answers. It gets pi's state, the
// kept messages after its cursor with their seq as the id, pi's text as it is
// written (no id: not kept), then the kept reply with its parts. Stop goes to
// pi.
func TestStreamChatShowsPiLive(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	old, err := w.svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "first")
	require.NoError(t, err)
	_, err = w.svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "add a health page")
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+BasePath+"/chats/"+chat.ID+"/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+bearerOf(t, w, "stream"))
	req.Header.Set("Last-Event-ID", strconv.FormatInt(old.Seq, 10))

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusOK, resp.StatusCode)

	lines := make(chan string, 100)

	go func() {
		defer close(lines)

		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if l := sc.Text(); l != "" && !strings.HasPrefix(l, ":") {
				lines <- l
			}
		}
	}()

	next := func() string {
		t.Helper()

		select {
		case l, ok := <-lines:
			require.True(t, ok, "the stream ended")

			return l
		case <-time.After(5 * time.Second):
			t.Fatal("no frame in time")

			return ""
		}
	}

	assert.Equal(t, "event: state", next())
	assert.JSONEq(t, `{"working":false}`, strings.TrimPrefix(next(), "data: "))
	assert.Equal(t, "id: "+strconv.FormatInt(old.Seq+1, 10), next(), "resumes after Last-Event-ID")
	assert.Equal(t, "event: message", next())
	assert.Contains(t, next(), "add a health page")
	assert.Equal(t, "event: queue", next(), "the queue comes as the stream opens, empty or not")
	assert.JSONEq(t, `{"items":[]}`, strings.TrimPrefix(next(), "data: "))

	w.pi.live <- coordinator.Frame{Event: coordinator.FrameDelta, Data: map[string]any{
		"kind": "text", "index": 0, "delta": "On ",
	}}
	assert.Equal(t, "event: delta", next(), "a live frame has no id")
	assert.JSONEq(t, `{"kind":"text","index":0,"delta":"On "}`, strings.TrimPrefix(next(), "data: "))

	_, err = w.svc.AddChatMessageParts(ctx, chat.ID, orchestration.ChatCoordinator, "On it.",
		json.RawMessage(`[{"type":"thinking","text":"plan"},{"type":"text","text":"On it."}]`))
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(next(), "id: "))
	assert.Equal(t, "event: message", next())

	var kept openapi.ChatMessage
	require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(next(), "data: ")), &kept))
	assert.Equal(t, openapi.ChatRoleCoordinator, kept.Role)
	require.NotNil(t, kept.Parts)
	assert.Equal(t, "plan", val((*kept.Parts)[0].Text))

	stopped, err := owner.AbortChatWithResponse(ctx, chat.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, stopped.StatusCode())
	assert.Equal(t, chat.ID, w.pi.aborted.Load())

	close(w.stop)

	for range lines {
		// Drain until the server ends the stream.
	}
}

// Scenario: the web reads a chat whose Run's Task was canceled. The list and
// the stream both send the wake-up with its event's Run, Task and status, and
// the owner's message without one.
func TestAWakeUpIsSentWithItsEvent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	chat, err := w.svc.CreateChat(ctx, "", "health page")
	require.NoError(t, err)

	_, err = w.svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "add a health page")
	require.NoError(t, err)

	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "health page", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)

	tasks, err := w.svc.CreateTasks(ctx, run.ID, []orchestration.NewTask{{Ref: "a", Spec: "a"}})
	require.NoError(t, err)
	require.NoError(t, w.svc.CancelTask(ctx, tasks[0].ID))

	_, err = w.svc.WakeChats(ctx)
	require.NoError(t, err)

	check := func(msgs []openapi.ChatMessage, how string) {
		t.Helper()

		require.Len(t, msgs, 2, how)
		assert.Nil(t, msgs[0].Wake, how+": an owner message reports no event")
		require.NotNil(t, msgs[1].Wake, how)
		assert.Equal(t, openapi.ChatWake{
			Event: openapi.WakeTaskStatus, RunId: &run.ID, TaskId: &tasks[0].ID, Status: ptr("canceled"),
		}, *msgs[1].Wake, how)
	}

	page, err := owner.ListChatMessagesWithResponse(ctx, chat.ID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, page.StatusCode())
	check(page.JSON200.Data, "list")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+BasePath+"/chats/"+chat.ID+"/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+bearerOf(t, w, "stream"))

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer func() { _ = resp.Body.Close() }()

	var streamed []openapi.ChatMessage

	sc := bufio.NewScanner(resp.Body)
	for message := false; len(streamed) < 2 && sc.Scan(); {
		switch l := sc.Text(); {
		case l == "event: message":
			message = true
		case message && strings.HasPrefix(l, "data: "):
			var m openapi.ChatMessage
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &m))
			streamed = append(streamed, m)
			message = false
		}
	}

	check(streamed, "stream")
	close(w.stop)
}

// Scenario: the owner manages nodes from the web. Adding one answers with a
// token that authenticates the node; draining, resuming and removing it show
// in the list. A coordinator token reads the nodes and changes none.
func TestOnlyTheOwnerChangesNodes(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("web", bearertoken.Owner)
	laptop, _ := w.token("laptop", bearertoken.Coordinator)

	refused, err := laptop.CreateNodeWithResponse(ctx, openapi.NewNode{Name: "zm"})
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, refused.Body, refused.StatusCode(), http.StatusForbidden))

	limit := 3
	created, err := owner.CreateNodeWithResponse(ctx, openapi.NewNode{Name: "zm", MaxDispatches: &limit})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
	assert.Equal(t, ptr(3), created.JSON201.Node.MaxDispatches)

	require.NotNil(t, created.JSON201.Token)

	node, _, err := w.svc.AuthenticateNodeToken(ctx, *created.JSON201.Token)
	require.NoError(t, err)
	assert.Equal(t, created.JSON201.Node.Id, node.ID)

	drained, err := owner.DrainNodeWithResponse(ctx, node.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, drained.StatusCode(), string(drained.Body))
	assert.Equal(t, openapi.NodeStatusDrained, drained.JSON200.Status)

	resumed, err := owner.ResumeNodeWithResponse(ctx, node.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resumed.StatusCode(), string(resumed.Body))
	assert.Equal(t, openapi.NodeStatusActive, resumed.JSON200.Status)

	blocked, err := laptop.RemoveNodeWithResponse(ctx, node.ID)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, blocked.Body, blocked.StatusCode(), http.StatusForbidden))

	removed, err := owner.RemoveNodeWithResponse(ctx, node.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, removed.StatusCode(), string(removed.Body))

	list, err := laptop.ListNodesWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, list.StatusCode())
	assert.Empty(t, list.JSON200.Data)

	again, err := owner.RemoveNodeWithResponse(ctx, node.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, again.StatusCode())
}

// Scenario: a worker stops at a Gate of two decisions (issue #1219). The owner's client reads each decision with its
// header and options, each option with its description, and the worker's summary above; it answers both at once, and
// an answer that leaves one out is refused.
func TestTheOwnerReadsAndAnswersAGateOfTwoDecisions(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "plan", CreatedBy: "web", Repo: "kl3inIT/demo"})
	require.NoError(t, err)

	waited := w.askFromAWorker(c, run.ID, "first a wait", orchestration.AddressCoordinator)
	options := []orchestration.Option{
		{Label: "One item each (Recommended)", Description: "Each request is its own item. From: Linear."},
		{Label: "Other", AllowsText: true},
	}
	require.NoError(t, w.svc.ReportFinished(ctx, w.workers[waited].next(), orchestration.Outcome{
		Result: orchestration.Result{Summary: "Planned #1206; two choices are left."},
		Gate: &orchestration.Ask{
			Header: "Items", Text: "Is each request one item?", Options: options, To: orchestration.AddressOwner,
			More: []orchestration.Part{{Header: "Server", Text: "Fix the server now?", Options: options}},
		},
	}))

	gate := openapi.QuestionModeGate
	open := openapi.QuestionStatusOpen
	listed, err := c.ListQuestionsWithResponse(ctx, &openapi.ListQuestionsParams{Status: &open})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	require.Len(t, listed.JSON200.Data, 1)

	q := listed.JSON200.Data[0]
	assert.Equal(t, gate, q.Mode)
	assert.Equal(t, "Planned #1206; two choices are left.", val(q.Summary))
	assert.Equal(t, "Items", val(q.Header))
	assert.Equal(t, "Each request is its own item. From: Linear.", val(q.Options[0].Description))
	assert.Nil(t, q.Options[1].Description, "Other has no description")
	require.Len(t, val(q.More), 1)
	assert.Equal(t, "Server", val(val(q.More)[0].Header))
	assert.Equal(t, "Fix the server now?", val(q.More)[0].Text)

	short, err := c.AnswerQuestionWithResponse(ctx, q.Id, openapi.Answer{Option: new(0)})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, short.StatusCode(), "each decision is answered")

	answered, err := c.AnswerQuestionWithResponse(ctx, q.Id, openapi.Answer{
		Option: new(0), More: &[]openapi.Choice{{Option: new(1), Text: new("after the release")}},
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, answered.StatusCode(), string(answered.Body))
	assert.Equal(t, openapi.QuestionStatusAnswered, answered.JSON200.Status)
	assert.Equal(t, &[]openapi.Choice{{Option: new(1), Text: new("after the release")}}, answered.JSON200.Answer.More)
}

func TestToDispatchExposesCoolingCode(t *testing.T) {
	t.Parallel()

	withCode := toDispatch(orchestration.Dispatch{
		ID: "dsp_1", TaskID: "tsk_1", NodeID: "nod_1", Status: orchestration.DispatchFailed,
		FailureClass: orchestration.FailureRateLimited,
		Result: &orchestration.Result{
			Summary: "quota exhausted", CoolingCode: orchestration.CoolingUsageLimit,
		},
	})
	require.NotNil(t, withCode.Result)
	require.NotNil(t, withCode.Result.CoolingCode)
	assert.Equal(t, openapi.CoolingUsageLimit, *withCode.Result.CoolingCode)

	withoutCode := toDispatch(orchestration.Dispatch{
		ID: "dsp_2", TaskID: "tsk_1", NodeID: "nod_1", Status: orchestration.DispatchFailed,
		FailureClass: orchestration.FailureWorkerError,
		Result:       &orchestration.Result{Summary: "boom"},
	})
	require.NotNil(t, withoutCode.Result)
	assert.Nil(t, withoutCode.Result.CoolingCode)
}
