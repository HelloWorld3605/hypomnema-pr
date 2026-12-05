// Package e2e runs both trees together: the control plane's node API over a
// real WebSocket and the node daemon with a fake Runner. It holds tests only,
// so neither binary links it; it is the one place allowed to import both
// trees (docs/decisions/2026-11-07-two-deployables.md).
package e2e

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const wait = 5 * time.Second

// fakeRunner records what the daemon asks of it; the test drives each worker.
type fakeRunner struct {
	mu       sync.Mutex
	workers  map[string]daemon.Reporter
	adopted  []string
	stops    []string
	released []string
	answers  map[string][]nodeproto.Question
	asked    map[string]string // report id → question id
	// withdrawn are the questions the worker withdrew, by report id.
	withdrawn map[string]bool
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		workers: map[string]daemon.Reporter{}, answers: map[string][]nodeproto.Question{}, asked: map[string]string{},
		withdrawn: map[string]bool{},
	}
}

func (r *fakeRunner) Start(_ context.Context, d statedb.Dispatch, w daemon.Reporter) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.workers[d.ID] = w

	return nil
}

func (r *fakeRunner) Adopt(_ context.Context, d statedb.Dispatch, w daemon.Reporter) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.workers[d.ID] = w
	r.adopted = append(r.adopted, d.ID)

	return nil
}

func (r *fakeRunner) Stop(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.stops = append(r.stops, id)
}

func (r *fakeRunner) Release(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.released = append(r.released, id)
}

func (r *fakeRunner) Answer(id string, q nodeproto.Question) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.answers[id] = append(r.answers[id], q)
}

func (r *fakeRunner) ItemsAcked(nodeproto.ItemsAck) {}

// Withdrawn says a question's ask was withdrawn, as withdraw recorded it.
func (r *fakeRunner) Steer(string, nodeproto.SteerMessage) {}

func (r *fakeRunner) Withdrawn(_, reportID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.withdrawn[reportID]
}

// withdraw records that the worker withdrew the question it asked with reportID.
func (r *fakeRunner) withdraw(reportID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.withdrawn[reportID] = true
}

func (r *fakeRunner) Asked(_, reportID, questionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.asked[reportID] = questionID
}

func (r *fakeRunner) worker(t *testing.T) daemon.Reporter {
	t.Helper()

	var w daemon.Reporter

	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()

		for _, x := range r.workers {
			w = x
		}

		return w != nil
	}, wait, 5*time.Millisecond, "a worker starts")

	return w
}

func (r *fakeRunner) snapshot() fakeRunner {
	r.mu.Lock()
	defer r.mu.Unlock()

	answers := map[string][]nodeproto.Question{}
	for k, v := range r.answers {
		answers[k] = append([]nodeproto.Question(nil), v...)
	}

	asked := map[string]string{}
	for k, v := range r.asked {
		asked[k] = v
	}

	return fakeRunner{
		adopted: append([]string(nil), r.adopted...), stops: append([]string(nil), r.stops...),
		released: append([]string(nil), r.released...), answers: answers, asked: asked,
	}
}

// world is a control plane with one node and one account, and the node's state file.
type world struct {
	t     *testing.T
	svc   *orchestration.Service
	clock *shiftClock
	url   string
	token string
	state string
	// leaseEvery is how often the node renews its leases; zero: the daemon's default.
	leaseEvery time.Duration
}

// shiftClock is the wall clock moved forward by what a test asks, as the
// control plane sees time pass while it is down.
type shiftClock struct {
	mu    sync.Mutex
	shift time.Duration
}

func (c *shiftClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return time.Now().Add(c.shift)
}

func (c *shiftClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.shift += d
}

func newWorld(t *testing.T) *world {
	t.Helper()

	return newWorldWithGateway(t, "")
}

const workerModel = "claude-opus-5-5"

func newWorldWithGateway(t *testing.T, upstreamURL string) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock := &shiftClock{}
	svc := orchestration.New(db, clock, platform.NewID)

	mux := http.NewServeMux()
	api := nodeapi.New(svc, slog.New(slog.DiscardHandler))
	if upstreamURL != "" {
		const providerSource = "name: fake\nkind: openai_compatible\nmodels: [fake-upstream]\napi_key_ref: vault:fake\n"
		_, err := svc.Profiles().ApplyProvider(t.Context(), "", providerSource+"base_url: "+upstreamURL+"/v1\n")
		require.NoError(t, err)

		gateway := modelgateway.New(db, clock, platform.NewID, fakeGatewayProvider(upstreamURL),
			func(context.Context, string) (string, error) { return "fake-provider-key", nil }).
			WithAllowPrivateProviders(true)
		_, err = gateway.ApplyModel(t.Context(), "name: "+workerModel+
			"\ntargets: [{provider: fake, model: fake-upstream}]\n")
		require.NoError(t, err)
		api.WithModelKeys(func(ctx context.Context, id, model string) (string, bool) {
			key, err := gateway.AddDispatchKey(ctx, id, model)

			return key, err == nil
		})
		modelgateway.NewServer(gateway, slog.New(slog.DiscardHandler), modelgateway.Config{}).Register(mux)
	}
	api.Register(mux)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, token, err := svc.AddNode(t.Context(), "node_a", 2)
	require.NoError(t, err)

	// A Claude Code worker runs through the model gateway (issue #381).
	_, err = svc.Profiles().ApplyProvider(t.Context(), "",
		"name: gateway\nkind: model_gateway\nmodels: ["+workerModel+"]\n")
	require.NoError(t, err)
	profileModel := "{provider: gateway}"
	if upstreamURL != "" {
		profileModel = "{provider: gateway, name: " + workerModel + "}"
	}
	_, _, err = svc.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: claude\nmodel: "+profileModel+"\n")
	require.NoError(t, err)

	return &world{
		t: t, svc: svc, clock: clock, url: srv.URL, token: token, state: filepath.Join(t.TempDir(), "node", "state.db"),
	}
}

// startNode runs a daemon over the node's state file until the returned stop is called.
func (w *world) startNode(r daemon.Runner, token string) (stop func() error) {
	w.t.Helper()

	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	require.NoError(w.t, err)

	d := daemon.New(daemon.Config{
		URL: w.url, Token: token, WorktreeRoot: "/srv/wt", Version: "test",
		Runtimes:   []nodeproto.RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "2.1.319"}},
		LeaseEvery: w.leaseEvery,
	}, db, r, slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithCancel(context.WithoutCancel(w.t.Context()))
	done := make(chan error, 1)

	go func() { done <- d.Run(ctx) }()

	stopped := false
	stop = func() error {
		if stopped {
			return nil
		}

		stopped = true

		cancel()
		err := <-done

		return errorsJoin(err, db.Close())
	}

	w.t.Cleanup(func() { _ = stop() })

	return stop
}

func errorsJoin(a, b error) error {
	if a != nil {
		return a
	}

	return b
}

// task creates a Run with one Task and lets the scheduler place it.
func (w *world) task() orchestration.Task {
	w.t.Helper()

	run, err := w.svc.CreateRun(w.t.Context(), orchestration.NewRun{
		Objective: "add Google login", CreatedBy: "owner", Repo: "kl3inIT/second-bite",
	})
	require.NoError(w.t, err)

	tasks, err := w.svc.CreateTasks(w.t.Context(), run.ID, []orchestration.NewTask{
		{Ref: "a", Profile: "implementer", Spec: "add the Google login button"},
	})
	require.NoError(w.t, err)

	require.Eventually(w.t, func() bool {
		s, err := w.svc.Schedule(w.t.Context())
		require.NoError(w.t, err)

		return len(s.Created) == 1
	}, wait, 10*time.Millisecond, "the node connects and the Task is placed")

	return tasks[0]
}

func (w *world) status(id string) orchestration.TaskStatus {
	w.t.Helper()

	task, err := w.svc.GetTask(w.t.Context(), id)
	require.NoError(w.t, err)

	return task.Status
}

func (w *world) eventually(id string, want orchestration.TaskStatus) {
	w.t.Helper()

	require.Eventually(w.t, func() bool { return w.status(id) == want }, wait, 5*time.Millisecond,
		"task %s becomes %s", id, want)
}

func success() nodeproto.Finished {
	code := 0

	return nodeproto.Finished{
		Summary:  "added the button; PR #7 is green",
		Evidence: []nodeproto.Evidence{{Kind: "pull_request", Ref: "kl3inIT/second-bite#7"}},
		Exit:     nodeproto.Exit{Kind: "exited", Code: &code},
	}
}

// Scenario: the whole path. The node is offered the Dispatch, accepts it,
// the worker starts and succeeds, and the node forgets it.
func TestNodeRunsATaskToSuccess(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	r := newFakeRunner()
	stop := w.startNode(r, w.token)
	task := w.task()

	worker := r.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.eventually(task.ID, orchestration.TaskRunning)
	const sha = "0123456789012345678901234567890123456789"
	head := nodeproto.PublishedHead{Branch: "hyp/" + task.ID, SHA: sha}
	require.NoError(t, worker.PublishedHead(t.Context(), head))

	require.NoError(t, worker.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)

	// A second handle on the node's state, read while the daemon runs.
	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)

	defer func() { _ = db.Close() }()

	require.Eventually(t, func() bool {
		held, err := db.List(t.Context())
		require.NoError(t, err)

		pending, err := db.Pending(t.Context())
		require.NoError(t, err)

		return len(held) == 0 && len(pending) == 0
	}, wait, 5*time.Millisecond, "the node forgets the Dispatch once its final report is acknowledged")
	published, err := w.svc.ListPublishedHeads(t.Context(), task.RunID)
	require.NoError(t, err)
	assert.Equal(t, []orchestration.PublishedHead{{Branch: head.Branch, SHA: sha}}, published)

	require.NoError(t, stop())
}

// slowStart is a Runner whose first Start does not return until released,
// as a repository's setup script that runs for minutes.
type slowStart struct {
	*fakeRunner

	once    sync.Once
	entered chan struct{}
	release chan struct{}

	mu      sync.Mutex
	started []string // the Tasks whose start returned, in order
}

func (r *slowStart) Start(ctx context.Context, d statedb.Dispatch, w daemon.Reporter) error {
	first := false
	r.once.Do(func() { first = true })

	if first {
		close(r.entered)
		<-r.release
	}

	r.mu.Lock()
	r.started = append(r.started, d.Offer.TaskID)
	r.mu.Unlock()

	return r.fakeRunner.Start(ctx, d, w)
}

func (r *slowStart) startedTasks() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.started...)
}

// Scenario: issue #218. One worker's start takes long (its worktree's setup
// script runs); the node keeps reading meanwhile and starts the next
// Dispatch, and the slow one starts when its setup ends.
func TestASlowStartDoesNotHoldTheNode(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	r := &slowStart{fakeRunner: newFakeRunner(), entered: make(chan struct{}), release: make(chan struct{})}
	w.startNode(r, w.token)

	// Released before the node stops (cleanups run last first), so a failure ends the test rather than hangs it.
	var released sync.Once

	free := func() { released.Do(func() { close(r.release) }) }
	t.Cleanup(free)

	first := w.task()

	select {
	case <-r.entered:
	case <-time.After(wait):
		t.Fatal("the first worker's start is not called")
	}

	second := w.task()

	require.Eventually(t, func() bool { return len(r.startedTasks()) == 1 }, wait, 5*time.Millisecond,
		"the second worker starts while the first one's setup runs")
	assert.Equal(t, []string{second.ID}, r.startedTasks())

	free()

	require.Eventually(t, func() bool { return len(r.startedTasks()) == 2 }, wait, 5*time.Millisecond,
		"the slow worker starts once its setup ends")
	assert.Equal(t, []string{second.ID, first.ID}, r.startedTasks())
}

// Scenario: the daemon restarts while its worker runs, and the worker
// finishes while no daemon is connected. The new daemon claims the
// Dispatch, is told to retain it, adopts the worker, and the queued final
// report is delivered from the outbox.
func TestRestartAdoptsTheWorkerAndReplaysTheOutbox(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()

	worker := first.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.eventually(task.ID, orchestration.TaskRunning)

	require.NoError(t, stop())

	second := newFakeRunner()
	w.startNode(second, w.token)
	adopted := second.worker(t)
	assert.Len(t, second.snapshot().adopted, 1)

	require.NoError(t, adopted.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)
}

// Scenario (issue #590): the worker finishes while no daemon is connected,
// so its final report waits in the outbox and the node no longer claims the
// Dispatch. The new daemon lists it as held, so the control plane does not
// end it lost, and the queued report settles it.
func TestRestartDeliversAFinalReportQueuedWhileAway(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()

	worker := first.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.eventually(task.ID, orchestration.TaskRunning)

	require.NoError(t, stop())

	// What the worker's shim does while no daemon runs: it ends the Dispatch and queues its report.
	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)

	h, err := db.Get(t.Context(), worker.ID())
	require.NoError(t, err)

	finished := success()
	payload, err := json.Marshal(finished)
	require.NoError(t, err)
	_, err = db.End(t.Context(), h.ID, nodeproto.Report{
		ReportID: "rep_while_away", Kind: nodeproto.ReportFinished, DispatchID: h.ID, Epoch: h.Epoch, Payload: payload,
	})
	require.NoError(t, err)
	require.NoError(t, db.Close())

	w.startNode(newFakeRunner(), w.token)
	w.eventually(task.ID, orchestration.TaskSucceeded)
}

// dispatch is the control plane's record of the Dispatch id.
func (w *world) dispatch(id string) orchestration.Dispatch {
	w.t.Helper()

	d, err := w.svc.GetDispatch(w.t.Context(), id)
	require.NoError(w.t, err)

	return d
}

// running starts a node that renews its leases every 200 ms and has it run a
// Task's worker; it returns the worker and the Task.
func (w *world) running() (daemon.Reporter, orchestration.Task) {
	w.t.Helper()

	w.leaseEvery = 200 * time.Millisecond
	r := newFakeRunner()
	w.startNode(r, w.token)
	task := w.task()

	worker := r.worker(w.t)
	require.NoError(w.t, worker.Started(w.t.Context(), "pid:42@1", "sess_1", nil))
	require.Eventually(w.t, func() bool {
		return w.dispatch(worker.ID()).Status == orchestration.DispatchRunning
	}, wait, 5*time.Millisecond, "the worker's start is recorded")

	return worker, task
}

// Scenario (issue #833): the control plane was away longer than a lease
// while the node stayed up. The node's next lease heartbeat is refused, so it
// says hello again; the hello renews the lease, and the reaper leaves the
// Dispatch running. The worker then finishes as usual.
func TestALeaseHeartbeatRefusedAfterTheLeasePassedRecovers(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	worker, task := w.running()

	w.clock.advance(orchestration.LeaseDuration + time.Minute)

	require.Eventually(t, func() bool {
		lease := w.dispatch(worker.ID()).LeaseExpiresAt

		return lease != nil && lease.After(w.clock.Now())
	}, wait, 10*time.Millisecond, "the node says hello again and its lease is renewed")

	reaped, err := w.svc.Reap(t.Context())
	require.NoError(t, err)
	assert.Empty(t, reaped.Unknown)

	d := w.dispatch(worker.ID())
	assert.Equal(t, orchestration.DispatchRunning, d.Status)
	assert.Equal(t, 1, d.Epoch, "retained, not reattached")

	require.NoError(t, worker.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)
}

// Scenario (issue #833, as on stc-hy-app): the reaper marked the Dispatch
// unknown, lease_lost, while its node stayed connected and the worker ran.
// The node's lease heartbeat is refused, it says hello again and is told to
// reattach; the Dispatch is running again at a new epoch, nothing is left
// unknown, and the worker's final report settles it.
func TestADispatchMarkedUnknownWhileItsNodeStaysConnectedIsReattached(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	worker, task := w.running()

	w.clock.advance(orchestration.LeaseDuration + time.Minute)

	reaped, err := w.svc.Reap(t.Context())
	require.NoError(t, err)

	if len(reaped.Unknown) == 0 {
		t.Skip("the node renewed its lease before the reaper ran; the other test covers that")
	}

	require.Equal(t, []string{worker.ID()}, reaped.Unknown)

	require.Eventually(t, func() bool {
		d := w.dispatch(worker.ID())

		return d.Status == orchestration.DispatchRunning && d.Epoch == 2
	}, wait, 10*time.Millisecond, "the node reattaches")

	// The worker reports at the epoch the node holds, which the reattach's answer moves on.
	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)

	defer func() { _ = db.Close() }()

	require.Eventually(t, func() bool {
		h, err := db.Get(t.Context(), worker.ID())

		return err == nil && h.Epoch == 2
	}, wait, 10*time.Millisecond, "the node takes the reattach's epoch")

	w.eventually(task.ID, orchestration.TaskRunning)

	require.NoError(t, worker.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)
}

// Scenario: the worker asks the owner. It learns the question's id, the
// answer reaches it, and once it acknowledges the answer it finishes.
func TestWorkerAsksAndGetsTheAnswer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	r := newFakeRunner()
	w.startNode(r, w.token)
	task := w.task()

	worker := r.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))

	reportID, err := worker.Ask(t.Context(), 1, nodeproto.Ask{
		Text: "goth or hand-written OAuth?", Options: []nodeproto.Option{{Label: "goth"}, {Label: "hand-written"}},
		To: "owner",
	})
	require.NoError(t, err)

	var questionID string

	require.Eventually(t, func() bool {
		questionID = r.snapshot().asked[reportID]

		return questionID != ""
	}, wait, 5*time.Millisecond, "the worker learns its question's id")

	first := 0
	_, err = w.svc.AnswerQuestion(t.Context(), questionID, orchestration.AddressOwner,
		orchestration.Answer{Option: &first})
	require.NoError(t, err)

	var got nodeproto.Question

	require.Eventually(t, func() bool {
		answers := r.snapshot().answers[worker.ID()]
		if len(answers) == 0 {
			return false
		}

		got = answers[0]

		return true
	}, wait, 5*time.Millisecond, "the answer reaches the worker")

	assert.Equal(t, questionID, got.ID)
	require.NotNil(t, got.Answer)
	assert.Equal(t, &first, got.Answer.Option)

	require.NoError(t, worker.AnswerReceived(t.Context(), questionID))
	require.NoError(t, worker.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)
}

// Scenario: the owner cancels the Task. The stop reaches the worker, the
// worker confirms it, and the Task is canceled.
func TestCancelStopsTheWorker(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	r := newFakeRunner()
	w.startNode(r, w.token)
	task := w.task()

	worker := r.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.eventually(task.ID, orchestration.TaskRunning)

	require.NoError(t, w.svc.CancelTask(t.Context(), task.ID))
	require.Eventually(t, func() bool { return len(r.snapshot().stops) > 0 }, wait, 5*time.Millisecond)

	require.NoError(t, worker.Stopped(t.Context(), nil))
	w.eventually(task.ID, orchestration.TaskCanceled)
}

// Scenario: a token the control plane does not know. The daemon stops.
func TestDaemonStopsOnARefusedToken(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)

	defer func() { _ = db.Close() }()

	d := daemon.New(daemon.Config{URL: w.url, Token: "hyn_wrong"}, db, newFakeRunner(), slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()

	require.ErrorIs(t, d.Run(ctx), daemon.ErrUnauthorized)
}

// Scenario: the control plane tells a node where its releases are. After
// its hello the node knows the place a newer version of itself comes from,
// which is the control plane's own setting and not something the node was
// installed with, and the control plane's own version, which its update loop
// hears at once (issue #783).
func TestHelloTellsTheNodeWhereItsReleasesAre(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	mux := http.NewServeMux()
	nodeapi.New(svc, slog.New(slog.DiscardHandler)).WithReleaseURL("https://releases.example/node/").Register(mux)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, token, err := svc.AddNode(t.Context(), "node_a", 2)
	require.NoError(t, err)

	state, err := statedb.Open(t.Context(), filepath.Join(t.TempDir(), "node", "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { _ = state.Close() })

	d := daemon.New(daemon.Config{URL: srv.URL, Token: token, WorktreeRoot: "/srv/wt", Version: "test"},
		state, newFakeRunner(), slog.New(slog.DiscardHandler))
	assert.Empty(t, d.ReleaseURL())
	assert.Empty(t, d.ControlPlaneVersion())

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)

	go func() { done <- d.Run(ctx) }()

	t.Cleanup(func() {
		cancel()

		if err := <-done; err != nil {
			t.Logf("the node ended with: %v", err)
		}
	})

	select {
	case <-d.Hellos():
	case <-time.After(wait):
		t.Fatal("the node's hello was not signaled")
	}

	assert.Equal(t, "https://releases.example/node", d.ReleaseURL())
	assert.Equal(t, platform.Version, d.ControlPlaneVersion())
}
