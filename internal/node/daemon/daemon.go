// Package daemon is the node's connection to the control plane (issue #32):
// it says hello with the Dispatches it holds, keeps one WebSocket open,
// accepts offered Dispatches, hands them to a Runner, and turns what the
// Runner reports into reports. Durable reports go through the outbox in
// statedb and are resent after every reconnect until acknowledged. It follows
// Omnara's machine daemon (internal/machinedaemon/client.go,
// client_socket.go, report_outbox.go at 0ef1711).
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/terminal"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Reconnect backoff and timers (Omnara client.go L154-159, L507-533).
const (
	backoffMin   = time.Second
	backoffMax   = 30 * time.Second
	writeTimeout = 10 * time.Second
	// LeaseEvery is how often a running Dispatch's lease is renewed; the
	// control plane's lease is 90 s.
	LeaseEvery = 30 * time.Second
	// retryTransient: a report answered transient_error is sent again after this.
	retryTransient = 5 * time.Second
)

// ErrUnauthorized is returned when the control plane refuses the node's token; the daemon stops.
var ErrUnauthorized = errors.New("the control plane refused the node token")

var errReplaced = errors.New("another connection of this node took over")

// errLeaseRefused ends a session whose lease heartbeat the control plane refused, so that the node says hello again:
// the hello renews a lease that ran out while the control plane was away, or offers a reattach once its outcome was
// marked unknown (issue #833). Omnara's daemon reconciles and registers again when its heartbeat is refused
// (internal/machinedaemon/client.go:147-170, "daemon connection lost; reconciling before reconnect").
var errLeaseRefused = errors.New("the control plane refused a lease heartbeat")

// Reporter is how a Runner reports what one worker does; *Worker is the
// daemon's.
type Reporter interface {
	ID() string
	Started(ctx context.Context, processRef, cliSessionRef string, cp *nodeproto.Checkpoint) error
	// Ask queues the question the worker asked as bridge question seq, under a report id derived from it (issue
	// #1553, Q5), and returns that id.
	Ask(ctx context.Context, seq int, a nodeproto.Ask) (string, error)
	// QueuedAsks are the worker's questions that wait in the outbox, in the order queued.
	QueuedAsks(ctx context.Context) ([]nodeproto.Report, error)
	// Withdraw takes a question out of the outbox if it waits there: its ask was withdrawn (issue #1553, Q4).
	Withdraw(ctx context.Context, reportID string) error
	AnswerReceived(ctx context.Context, questionID string) error
	MessageAcked(ctx context.Context, ack nodeproto.MessageAck) error
	PublishedHead(ctx context.Context, head nodeproto.PublishedHead) error
	// TurnUsage reports what a turn of a worker that calls its model from the node consumed, under a report id its
	// Dispatch and turn make (TurnUsageReportID), so a turn reported again is the same report (issue #2118).
	TurnUsage(ctx context.Context, u nodeproto.TurnUsage) error
	Finished(ctx context.Context, f nodeproto.Finished) error
	Exited(ctx context.Context, cp *nodeproto.Checkpoint) error
	Stopped(ctx context.Context, cp *nodeproto.Checkpoint) error
}

// Runner runs workers. Its methods return quickly, but for Start; what a
// worker does comes back through its Reporter.
type Runner interface {
	// Start runs the worker of an accepted Dispatch. It may take minutes, as
	// it makes the worktree first; the daemon calls it on its own goroutine.
	Start(ctx context.Context, d statedb.Dispatch, r Reporter) error
	// Adopt takes back a Dispatch whose worker may still run, after the
	// daemon restarted or the outcome was marked unknown.
	Adopt(ctx context.Context, d statedb.Dispatch, r Reporter) error
	// Stop asks the worker to stop; the Runner reports Stopped when it has.
	Stop(id string)
	// Release stops following and kills the worker, reporting nothing: the
	// Dispatch is no longer the node's.
	Release(id string)
	// Answer passes an answer to the worker that asked.
	Answer(id string, q nodeproto.Question)
	// Steer delivers a live message to a running worker (issue #688).
	Steer(id string, m nodeproto.SteerMessage)
	// Asked tells the worker the id of the question it asked with reportID.
	Asked(id, reportID, questionID string)
	// Refused tells the worker the control plane refused for good the question it asked with reportID, and why
	// (issue #1518); a failure that may pass is never one: the question is sent again.
	Refused(id, reportID, reason string)
	// Withdrawn says the worker withdrew the question it asked with reportID: the daemon does not send it (issue
	// #1553, Q4).
	Withdrawn(id, reportID string) bool
	// ItemsAcked passes on the control plane's answer to a transcript batch sent with SendItems.
	ItemsAcked(ack nodeproto.ItemsAck)
}

// BackgroundWorkChecker is optionally implemented by a Runner that tracks in-turn non-daemon backgrounded commands
// (issue #2057). When it reports true for a Dispatch, renewLeases tags its ReportHeartbeat with BackgroundWork so
// the control plane refreshes progress_at instead of escalating StallAfter during a silent command.
type BackgroundWorkChecker interface {
	WorkingInBackground(id string) bool
}

// Config is what the daemon needs to reach its control plane.
type Config struct {
	// URL is the control plane's base URL, such as https://hypomnema.example.
	URL          string
	Token        string
	WorktreeRoot string
	Version      string
	Runtimes     []nodeproto.RuntimeInfo
	System       nodeproto.SystemInfo
	// Stats measures the machine for a heartbeat; nil, or a nil result: the heartbeat carries none.
	Stats       func(ctx context.Context) *nodeproto.SystemStats
	Disk        func(ctx context.Context) nodeproto.DiskSpace
	DiskFloor   int64
	Maintenance *Maintenance
	// Reach reports whether this machine reaches a git host; nil: the node says nothing about hosts.
	Reach func(ctx context.Context, host string) bool
	// Terminal holds the shells opened from the web; nil: this node opens none.
	Terminal *terminal.Manager
	// Device is the device the node's configuration says it holds, said at hello; empty for none (issue #417).
	Device string
	// KVM says whether /dev/kvm can be used now, asked at each hello; nil: it cannot.
	KVM func() bool
	// TempIsolation says whether workers get their temp directory as /tmp, said at hello (issue #895); nil: the
	// node says nothing.
	TempIsolation *nodeproto.TempIsolation
	// MemoryLimit says whether workers run under the node's memory ceiling, said at hello (issue #1313); nil: the
	// node says nothing.
	MemoryLimit *nodeproto.MemoryLimit
	// BootID is the machine's boot ID, read once as the node started, said at each connect's hello and never at a
	// check of an install (issue #1608); empty: none could be read, and the hello leaves it out.
	BootID string
	// WorkerMemoryMax is given the ceiling the control plane sends at hello and with each heartbeat's
	// acknowledgement, 0 for none, when it sends one (issue #1313); nil: the node applies none.
	WorkerMemoryMax func(ctx context.Context, memoryMax int64)
	// Phone is the phone the node holds, started and stopped when the control plane asks; nil: none.
	Phone Phone
	// WatchPhone opens a view of that phone's screen for the owner (issue #417, step 3); nil: none.
	WatchPhone func(ctx context.Context) PhoneView
	// InstallTool has a tool the control plane named on this machine and says what the node has of it; nil: the node
	// installs none. A node that installs tools keeps its own copies of the agent CLIs too (issue #919).
	InstallTool func(ctx context.Context, tool nodeproto.Tool) nodeproto.ToolState
	// FindRuntimes finds the agent CLIs again once the tools installed changed, since the control plane has the
	// node install some (issue #107); nil: Runtimes stay as found at start.
	FindRuntimes func(ctx context.Context, tools []nodeproto.ToolState) []nodeproto.RuntimeInfo
	// Commands runs an agent's commands on the machine (issue #543); nil: the node runs none.
	Commands Commands
	// Takes are the takes the phone films (issue #817), said at hello and uploaded; nil: none.
	Takes Takes
	// LeaseEvery is how often a running Dispatch's lease is renewed; zero: LeaseEvery.
	LeaseEvery time.Duration
	// Agy serves the model gateway's Antigravity turns with the official CLI (issue #1867); nil: the node answers
	// that it has none.
	Agy Agy
	// Checkpoints diffs and restores hidden Git checkpoints in a worktree (issue #1980); nil: unsupported.
	Checkpoints Checkpoints
	// WorktreeDiff computes branch or working-tree diffs for a worktree (issue #1981); nil: unsupported.
	WorktreeDiff WorktreeDiff
}

// Checkpoints performs hidden Git checkpoint diff and restore operations on a worktree (worktree.Maker).
type Checkpoints interface {
	DiffCheckpoints(ctx context.Context, path, fromRef, toRef string, maxBytes int) (worktree.CheckpointDiff, error)
	RestoreCheckpoint(ctx context.Context, path, targetRef, preRewindRef string) (worktree.RestoreResult, error)
}

// WorktreeDiff computes changed-file summaries and bounded unified patches for a worktree (worktree.Maker).
type WorktreeDiff interface {
	DiffWorktree(
		ctx context.Context, worktreePath, baseRef string, opts worktree.WorktreeDiffOptions,
	) (worktree.WorktreeDiff, error)
}

// Agy serves one agy request (internal/node/agy.Service).
type Agy interface {
	Serve(ctx context.Context, req nodeproto.AgyRequest, emit func(nodeproto.AgyEvent) error) error
}

// Phone is the phone a node holds (issue #417); *device.Manager is the
// node's, and the end-to-end tests give a fake.
type Phone interface {
	Status() nodeproto.DeviceState
	// Ask has the phone started (start) or stopped and returns at once; the work, minutes for a start, is
	// done on the phone's own goroutine. The daemon asks in the order the messages came, and the latest wins.
	Ask(ctx context.Context, start bool)
	// Changed is told each time the state changes.
	Changed() <-chan struct{}
	// Call runs one of an agent's phone tools, the phone started first when it is not running, and returns
	// the tool's result (issue #417, step 2).
	Call(ctx context.Context, agent, tool string, arguments json.RawMessage) nodeproto.DeviceAnswer
}

// Daemon is one node's connection.
type Daemon struct {
	diskWorkers sync.RWMutex
	maintenance chan struct{}
	// dryRuns are the requests of `hypomnema-node cleanup --dry-run`, which the maintenance loop of the session
	// answers between its passes (issue #1472).
	dryRuns chan chan<- CleanupReport
	// diskBlocked says the last trim of the caches left the worktree volume below its floor (issue #1017).
	// diskRecoveries counts the heartbeats that found it at or above the floor again, each of which clears
	// diskBlocked, so that a trim that began before one does not set it. diskMu guards both, so a heartbeat never
	// reads what such a trim found.
	diskMu         sync.Mutex
	diskBlocked    bool
	diskRecoveries uint64
	diskProbe      chan struct{}
	statsProbe     chan struct{}
	cfg            Config
	db             *statedb.DB
	runner         Runner
	logger         *slog.Logger
	http           *http.Client
	newID          func(prefix string) string
	// instance identifies this process to the control plane.
	instance string

	mu        sync.Mutex
	out       chan nodeproto.Message // the current session's send queue; nil while disconnected
	ephemeral map[string]nodeproto.Report
	known     map[string]bool // Dispatches the Runner has this process
	starts    map[string]context.CancelCauseFunc
	stops     map[string]bool
	// released holds the starts a release canceled, while they return.
	released map[string]bool
	// hosts knows which git hosts this machine reaches; nil when the node does not try.
	hosts *hostWatch
	// releaseURL is where the control plane said the node's releases are and controlPlaneVersion its own
	// version, both "" until the first hello; hellos is signaled after each hello (issue #783).
	releaseURL          string
	controlPlaneVersion string
	// questionParts is what the control plane said at the last hello: it keeps a question's several decisions
	// (issue #1219). A question reported on a connection without it is folded into one (oneQuestionOf).
	questionParts bool
	// asksAcrossEpochs is what the control plane said at the last hello: it answers a question asked again at a
	// later epoch with the one it kept (issue #1553, Q6). Only then does a question wait behind its Dispatch's
	// reattach and move to the epoch the reattach gives (Q1, Q2); otherwise the node replays as before.
	asksAcrossEpochs bool
	hellos           chan struct{}
	// uploadNow has the takes' uploads tried at once (takes.go).
	uploadNow chan struct{}
	// base is Run's context, for what outlives one socket: a terminal's connection.
	base context.Context //nolint:containedctx // set once by Run, read by goroutines Run owns
	// tools has the tools the control plane names installed; nil when the node installs none.
	tools *toolWatch
	// starting holds the workers being started; Run waits for them before it returns.
	starting sync.WaitGroup

	// runtimes are the agent CLIs found last, said at hello; foundWith the tools they were found with.
	runtimesMu sync.Mutex
	runtimes   []nodeproto.RuntimeInfo
	foundWith  []nodeproto.ToolState
}

// New returns a Daemon.
func New(cfg Config, db *statedb.DB, runner Runner, logger *slog.Logger) *Daemon {
	var hosts *hostWatch
	if cfg.Reach != nil {
		hosts = newHostWatch(cfg.Reach)
	}

	var tools *toolWatch
	if cfg.InstallTool != nil {
		tools = newToolWatch(cfg.InstallTool)
	}

	return &Daemon{
		hosts: hosts, tools: tools, runtimes: cfg.Runtimes,
		cfg: cfg, db: db, runner: runner, logger: logger, http: &http.Client{Timeout: 30 * time.Second},
		newID: platform.NewID, instance: platform.NewID("ins"),
		ephemeral: map[string]nodeproto.Report{}, known: map[string]bool{},
		starts: map[string]context.CancelCauseFunc{}, stops: map[string]bool{}, released: map[string]bool{},
		diskProbe: make(chan struct{}, 1), statsProbe: make(chan struct{}, 1), maintenance: make(chan struct{}, 1),
		dryRuns: make(chan chan<- CleanupReport),
		hellos:  make(chan struct{}, 1), uploadNow: make(chan struct{}, 1),
	}
}

// ReleaseURL is where the control plane said the node's releases are, "" before the first hello.
func (d *Daemon) ReleaseURL() string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.releaseURL
}

// ControlPlaneVersion is the version the control plane said at the last hello, "" before the first.
func (d *Daemon) ControlPlaneVersion() string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.controlPlaneVersion
}

// Hellos receives once after each hello that set ReleaseURL and ControlPlaneVersion; hellos between two
// receives are one.
func (d *Daemon) Hellos() <-chan struct{} { return d.hellos }

// Run keeps the node connected until ctx ends or the token is refused.
func (d *Daemon) Run(ctx context.Context) error {
	d.base = ctx
	err := d.run(ctx)

	// A worker being started ends its start with ctx; its report waits in the outbox.
	d.starting.Wait()

	return err
}

func (d *Daemon) run(ctx context.Context) error {
	wait := backoffMin

	if d.hosts != nil {
		go d.hosts.run(ctx)
	}

	if d.tools != nil {
		go d.tools.run(ctx)
	}

	go d.uploadTakes(ctx)

	for {
		healthy, err := d.connectOnce(ctx)

		switch {
		case ctx.Err() != nil:
			return nil //nolint:nilerr // ending with ctx is how the daemon stops
		case errors.Is(err, ErrUnauthorized):
			return err
		case healthy:
			wait = backoffMin
		}

		if err != nil {
			d.logger.WarnContext(ctx, "disconnected from the control plane",
				slog.String("event", "node.disconnected"), slog.String("error", err.Error()),
				slog.Duration("retry_in", wait))
		}

		// Jitter between half and the full delay (Omnara).
		delay := wait/2 + time.Duration(rand.Int64N(int64(wait/2)+1)) //nolint:gosec // jitter, not security

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}

		wait = min(wait*2, backoffMax)
	}
}

// connectOnce says hello, applies the dispositions and holds one session. It
// reports whether the session got as far as a heartbeat acknowledgement.
func (d *Daemon) connectOnce(ctx context.Context) (bool, error) {
	held, err := d.db.List(ctx)
	if err != nil {
		return false, err
	}

	// Every Dispatch held is listed, so the control plane ends the ones the
	// node lost (issue #590): an accept or a final report still queued settles
	// the others.
	claims, ids := []nodeproto.Claim{}, make([]string, 0, len(held))
	for _, h := range held {
		ids = append(ids, h.ID)

		if h.State == statedb.StateAccepted && h.Epoch > 0 {
			claims = append(claims, nodeproto.Claim{DispatchID: h.ID, Epoch: h.Epoch})
		}
	}

	resp, err := d.hello(ctx, claims, ids)
	if err != nil {
		return false, err
	}

	// Said before the dispositions, which queue reattaches and let the adopted workers relay their questions.
	d.mu.Lock()
	d.asksAcrossEpochs = resp.AsksAcrossEpochs
	d.mu.Unlock()

	if err := d.dispose(ctx, held, resp.Dispositions); err != nil {
		return false, err
	}

	d.mu.Lock()
	d.releaseURL = resp.ReleaseURL
	d.controlPlaneVersion = resp.ControlPlaneVersion
	d.questionParts = resp.QuestionParts
	d.mu.Unlock()

	d.settleTakes(ctx, resp)

	select {
	case d.hellos <- struct{}{}:
	default: // one not yet received already says it
	}

	d.hosts.ask(resp.GitHosts)
	d.tools.ask(resp.Tools)
	d.workerMemory(ctx, resp.WorkerMemoryMax)

	return d.session(ctx, time.Duration(resp.HeartbeatAfterMs)*time.Millisecond)
}

// workerMemory passes the control plane's ceiling for the workers on, when it said one (issue #1313).
func (d *Daemon) workerMemory(ctx context.Context, memoryMax *int64) {
	if d.cfg.WorkerMemoryMax != nil && memoryMax != nil {
		d.cfg.WorkerMemoryMax(ctx, *memoryMax)
	}
}

// Hello says hello once, claiming nothing, and returns the node's id. It
// checks an install.
func (d *Daemon) Hello(ctx context.Context) (string, error) {
	resp, err := d.hello(ctx, []nodeproto.Claim{}, nil)
	if err != nil {
		return "", err
	}

	return resp.NodeID, nil
}

// hello says hello with the Dispatches claimed. held, when not nil, is every
// Dispatch the node holds; nil says nothing of them, as a check of an install.
func (d *Daemon) hello(ctx context.Context, claims []nodeproto.Claim, held []string) (nodeproto.HelloResponse, error) {
	body, err := json.Marshal(nodeproto.HelloRequest{
		Held: held, ListsHeld: held != nil,
		DiskPolicy: d.cfg.Disk != nil, TaskBranches: true, ManagedCLIs: d.cfg.InstallTool != nil,
		InstanceID: d.instance, DaemonVersion: d.cfg.Version, WorktreeRoot: d.cfg.WorktreeRoot,
		Runtimes: d.currentRuntimes(), System: d.cfg.System, Claims: claims, Terminal: d.cfg.Terminal != nil,
		Device: d.cfg.Device, KVM: d.cfg.KVM != nil && d.cfg.KVM(), DeviceState: d.phoneState(),
		QuestionParts: true, GitHubApp: true, Takes: d.heldTakes(), ListsTakes: d.cfg.Takes != nil && held != nil,
		TempIsolation: d.cfg.TempIsolation, MemoryLimit: d.cfg.MemoryLimit, BootID: d.connectBootID(held),
		ConfirmsExits: d.confirmsExits(ctx),
	})
	if err != nil {
		return nodeproto.HelloResponse{}, fmt.Errorf("encoding hello: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(d.cfg.URL, "/")+nodeproto.PathHello,
		bytes.NewReader(body))
	if err != nil {
		return nodeproto.HelloResponse{}, fmt.Errorf("building hello: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+d.cfg.Token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := d.http.Do(req)
	if err != nil {
		return nodeproto.HelloResponse{}, fmt.Errorf("saying hello: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nodeproto.HelloResponse{}, ErrUnauthorized
	case resp.StatusCode != http.StatusOK:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

		return nodeproto.HelloResponse{}, fmt.Errorf("hello answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}

	var out nodeproto.HelloResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, nodeproto.MaxMessageBytes)).Decode(&out); err != nil {
		return nodeproto.HelloResponse{}, fmt.Errorf("decoding hello: %w", err)
	}

	return out, nil
}

// connectBootID is the boot ID a hello says: the machine's at a connect, none at a check of an install, whose
// hello lists nothing it holds (issue #1608).
func (d *Daemon) connectBootID(held []string) string {
	if held == nil {
		return ""
	}

	return d.cfg.BootID
}

// confirmsExits says the hello may vouch that the node's exited reports come from confirmed exits: no exited report
// an earlier release queued, from an exit it may have made up while a process of the worker lived, waits in the
// outbox (review round 1 of PR #1709). Such a report keeps its old meaning: it is sent under a hello that does not
// say it, and once it is settled the next hello says it again. An outbox that cannot be read vouches for nothing.
func (d *Daemon) confirmsExits(ctx context.Context) bool {
	if d.db == nil {
		return true
	}

	pending, err := d.db.Pending(ctx)
	if err != nil {
		d.logger.WarnContext(ctx, "could not read the outbox for exits of an earlier release",
			slog.String("event", "node.outbox_read_failed"), slog.String("error", err.Error()))

		return false
	}

	for _, r := range pending {
		if r.Kind != nodeproto.ReportExited {
			continue
		}

		var exited nodeproto.Exited
		if len(r.Payload) == 0 || json.Unmarshal(r.Payload, &exited) != nil || !exited.Confirmed {
			return false
		}
	}

	return true
}

// dispose applies the control plane's answer for each claimed Dispatch, and
// takes back the ones retained that this process does not run yet.
func (d *Daemon) dispose(ctx context.Context, held []statedb.Dispatch, ds []nodeproto.Disposition) error {
	kinds := map[string]string{}
	for _, x := range ds {
		kinds[x.DispatchID] = x.Kind
	}

	reattaching, err := d.reattaching(ctx, held)
	if err != nil {
		return err
	}

	for _, h := range held {
		switch kinds[h.ID] {
		case nodeproto.DispositionRelease:
			// A release is no stop: a start still running is canceled, and the worker released, never asked to stop,
			// which would retry the kill of its scope (N4 of the joint design for issues #1546 and #1548).
			d.cancelStart(h.ID, true)
			d.runner.Release(h.ID)
			d.forget(h.ID)

			if err := d.db.Remove(ctx, h.ID); err != nil {
				return err
			}
		case nodeproto.DispositionReattach:
			// A reattach still queued, from before a restart, is the one sent: a second would be refused once the
			// first is taken, and its refusal would release the worker the first kept (issue #1498; Omnara keeps one
			// report per slot, statedb reportBySlotTx). One older than the epoch held was answered already and is
			// not sent, so it does not stand for this one (issue #1548).
			if !reattaching[h.ID] {
				if err := d.submit(ctx, nodeproto.Report{
					Kind: nodeproto.ReportReattach, DispatchID: h.ID, Epoch: h.Epoch,
					Payload: mustJSON(nodeproto.Reattach{ProcessRef: h.ProcessRef}),
				}); err != nil {
					return err
				}
			}

			if err := d.adopt(ctx, h); err != nil {
				return err
			}
		case nodeproto.DispositionRetain:
			if err := d.adopt(ctx, h); err != nil {
				return err
			}
		}
	}

	return nil
}

func (d *Daemon) adopt(ctx context.Context, h statedb.Dispatch) error {
	if !d.remember(h.ID) {
		return nil
	}

	if err := d.runner.Adopt(ctx, h, d.worker(h.ID)); err != nil {
		return fmt.Errorf("adopting %s: %w", h.ID, err)
	}

	return nil
}

// remember records that this process runs id; it reports false if it already did.
func (d *Daemon) remember(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.known[id] {
		return false
	}

	d.known[id] = true

	return true
}

func (d *Daemon) forget(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	delete(d.known, id)
	delete(d.stops, id)
}

func (d *Daemon) session(ctx context.Context, heartbeat time.Duration) (bool, error) {
	url := "ws" + strings.TrimPrefix(strings.TrimSuffix(d.cfg.URL, "/"), "http") + nodeproto.PathSocket

	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPClient: d.http, HTTPHeader: http.Header{"Authorization": {"Bearer " + d.cfg.Token}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return false, ErrUnauthorized
		}

		return false, fmt.Errorf("opening the socket: %w", err)
	}

	conn.SetReadLimit(nodeproto.MaxMessageBytes)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	out, err := d.openOut(ctx)
	if err != nil {
		_ = conn.Close(websocket.StatusGoingAway, "")
		return false, err
	}

	defer d.closeOut()

	errs := make(chan error, 2)
	in := make(chan nodeproto.Message)

	go func() { errs <- readLoop(ctx, conn, in) }()
	go func() { errs <- writeLoop(ctx, conn, out) }()

	var acks chan nodeproto.CleanupAck
	if d.cfg.Maintenance != nil {
		acks = make(chan nodeproto.CleanupAck, 1)
		go d.maintain(ctx, out, acks)
	}

	healthy, err := d.loop(ctx, in, errs, heartbeat, acks)
	cancel()

	status := websocket.StatusNormalClosure
	if err != nil {
		status = websocket.StatusGoingAway
	}

	_ = conn.Close(status, "")

	return healthy, err
}

func (d *Daemon) loop(ctx context.Context, in <-chan nodeproto.Message, errs <-chan error, heartbeat time.Duration,
	acks chan<- nodeproto.CleanupAck,
) (bool, error) {
	if heartbeat <= 0 {
		heartbeat = nodeproto.HeartbeatEvery
	}

	beat := time.NewTimer(0)
	defer beat.Stop()

	every := d.cfg.LeaseEvery
	if every <= 0 {
		every = LeaseEvery
	}

	lease := time.NewTicker(every)
	defer lease.Stop()

	healthy := false

	// A change of the phone's state is said at once, with a heartbeat; a node without one never hears of any.
	var phone <-chan struct{}
	if d.cfg.Phone != nil {
		phone = d.cfg.Phone.Changed()
	}

	for {
		select {
		case <-ctx.Done():
			return healthy, nil
		case err := <-errs:
			return healthy, err
		case <-phone:
			d.heartbeatAsync(ctx)
		case <-beat.C:
			d.heartbeatAsync(ctx)
			beat.Reset(heartbeat)
		case <-lease.C:
			if err := d.renewLeases(ctx); err != nil {
				return healthy, err
			}
		case msg := <-in:
			if msg.Type == nodeproto.TypeCleanupAck {
				if err := deliverCleanup(ctx, msg.Payload, acks); err != nil {
					return healthy, err
				}
				continue
			}
			if msg.Type == nodeproto.TypeHeartbeatAck {
				healthy = true

				var ack nodeproto.HeartbeatAck
				if json.Unmarshal(msg.Payload, &ack) == nil {
					if ack.HeartbeatAfterMs > 0 {
						heartbeat = time.Duration(ack.HeartbeatAfterMs) * time.Millisecond
					}

					d.hosts.ask(ack.GitHosts)
					d.tools.ask(ack.Tools)
					d.workerMemory(ctx, ack.WorkerMemoryMax)
				}

				continue
			}

			if err := d.handle(ctx, msg); err != nil {
				return healthy, err
			}
		}
	}
}

// openOut replays the outbox in order (Omnara report_outbox.go) before live sends can use the session.
func (d *Daemon) openOut(ctx context.Context) (chan nodeproto.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	pending, err := d.db.Pending(ctx)
	if err != nil {
		return nil, err
	}

	held, err := d.db.List(ctx)
	if err != nil {
		return nil, err
	}

	epochs := heldEpochs(held)
	out := make(chan nodeproto.Message, len(pending)+256)
	starting := map[string]bool{}
	reattaching := map[string]bool{}
	for _, r := range pending {
		if d.asksAcrossEpochs && r.Kind == nodeproto.ReportReattach && !staleReattach(r, epochs) {
			reattaching[r.DispatchID] = true
		}
	}
	for _, r := range pending {
		if staleReattach(r, epochs) {
			d.logger.InfoContext(ctx, "an answered reattach left in the outbox is not sent again",
				slog.String("event", "node.reattach_stale"), slog.String("dispatch_id", r.DispatchID),
				slog.Int("epoch", r.Epoch), slog.Int("held_epoch", epochs[r.DispatchID]))

			if err := d.db.Done(ctx, r.ReportID); err != nil {
				return nil, err
			}

			continue
		}

		if starting[r.DispatchID] && waitsForStart(r) {
			continue
		}

		if r.Kind == nodeproto.ReportStarted {
			starting[r.DispatchID] = true
		}

		if reattaching[r.DispatchID] && waitsForReattach(r) {
			continue
		}

		if d.withdrawn(ctx, r) {
			continue
		}

		if msg, err := reportMessage(r, d.questionParts); err == nil {
			out <- msg
		}
	}
	d.out = out

	return out, nil
}

// renewLeases sends a lease heartbeat for each running Dispatch. One whose
// reattach is still queued has no lease until the reattach is answered, and a
// heartbeat at its old epoch would be refused and make the node say hello again
// claiming that old epoch (issue #833).
func (d *Daemon) renewLeases(ctx context.Context) error {
	held, err := d.db.List(ctx)
	if err != nil {
		return err
	}

	reattaching, err := d.reattaching(ctx, held)
	if err != nil {
		return err
	}

	checker, _ := d.runner.(BackgroundWorkChecker)

	for _, h := range held {
		if h.State == statedb.StateAccepted && !reattaching[h.ID] {
			var payload json.RawMessage
			if checker != nil && checker.WorkingInBackground(h.ID) {
				payload = mustJSON(nodeproto.DispatchHeartbeat{BackgroundWork: true})
			}

			d.ephemeralReport(nodeproto.Report{
				Kind: nodeproto.ReportHeartbeat, DispatchID: h.ID, Epoch: h.Epoch, Payload: payload,
			})
		}
	}

	return nil
}

// reattaching lists the Dispatches of held whose reattach at the epoch held waits in the outbox.
func (d *Daemon) reattaching(ctx context.Context, held []statedb.Dispatch) (map[string]bool, error) {
	pending, err := d.db.Pending(ctx)
	if err != nil {
		return nil, err
	}

	epochs := heldEpochs(held)
	out := map[string]bool{}
	for _, r := range pending {
		if r.Kind == nodeproto.ReportReattach && !staleReattach(r, epochs) {
			out[r.DispatchID] = true
		}
	}

	return out, nil
}

// heldEpochs maps each Dispatch held to the epoch it is held at.
func heldEpochs(held []statedb.Dispatch) map[string]int {
	epochs := make(map[string]int, len(held))
	for _, h := range held {
		epochs[h.ID] = h.Epoch
	}

	return epochs
}

// staleReattach says a queued reattach is older than the epoch its Dispatch is held at: the answer that moved the
// epoch was applied, and the node stopped before it removed the report (issue #1548). Sent again it is refused, and
// the refusal would release a worker the control plane holds running. A queued message stamped with an older epoch
// or index is not acted on once a newer one is held (Nomad client.go updateAlloc's AllocModifyIndex check; Omnara
// report_outbox.go skips on replay what the local state says is settled).
func staleReattach(r nodeproto.Report, epochs map[string]int) bool {
	epoch, held := epochs[r.DispatchID]

	return r.Kind == nodeproto.ReportReattach && held && r.Epoch < epoch
}

func (d *Daemon) closeOut() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.out = nil
}

// send queues a message on the current session and reports whether it did;
// while disconnected it is dropped (durable reports are in the outbox and
// replayed).
// heartbeat is the heartbeat message, with the machine's measurement when there is one.
func (d *Daemon) heartbeat(ctx context.Context) nodeproto.Message {
	hb := nodeproto.Heartbeat{Reaches: d.hosts.said(), Tools: d.tools.said(), Device: d.phoneState()}
	if d.cfg.Disk != nil {
		disk := d.measureDisk(ctx)
		d.diskMu.Lock()
		if disk.AllowsWork() {
			d.diskRecoveries++
			d.diskBlocked = false
		}
		disk.Blocked = d.diskBlocked && disk.FreeBytes != nil && !disk.AllowsWork()
		d.diskMu.Unlock()
		hb.Disk = &disk
	}
	hb.Stats = d.measureStats(ctx)

	hb.Runtimes = d.changedRuntimes(ctx, hb.Tools)

	if hb.Disk != nil || hb.Stats != nil || hb.Reaches != nil || hb.Tools != nil ||
		hb.Runtimes != nil || hb.Device != nil {
		if msg, err := nodeproto.Encode(nodeproto.TypeHeartbeat, hb); err == nil {
			return msg
		}
	}

	return nodeproto.Message{Type: nodeproto.TypeHeartbeat}
}

func (d *Daemon) send(msg nodeproto.Message) bool {
	d.mu.Lock()
	out := d.out
	d.mu.Unlock()

	if out == nil {
		return false
	}

	select {
	case out <- msg:
		return true
	default:
		d.logger.Warn("send queue full; dropping a message",
			slog.String("event", "node.send_dropped"), slog.String("type", string(msg.Type)))

		return false
	}
}

// SendItems sends a batch of a worker's transcript (issue #43) and reports
// whether it was queued. Nothing keeps it: the Runner sends it again until
// ItemsAcked says the control plane has it.
func (d *Daemon) SendItems(b nodeproto.Items) bool {
	msg, err := nodeproto.Encode(nodeproto.TypeItems, b)
	if err != nil || len(msg.Payload) > nodeproto.MaxMessageBytes-1024 {
		d.logger.Warn("a transcript batch cannot be sent",
			slog.String("event", "node.items_unsendable"), slog.String("dispatch_id", b.DispatchID))

		return false
	}

	return d.send(msg)
}

func (d *Daemon) sendReport(r nodeproto.Report) {
	d.mu.Lock()
	parts := d.questionParts
	d.mu.Unlock()

	if msg, err := reportMessage(r, parts); err == nil {
		d.send(msg)
	}
}

// waitsForStart says a durable report of a Dispatch must not reach the control plane before the Dispatch's start
// does: what the worker did after it started (issue #1444).
func waitsForStart(r nodeproto.Report) bool {
	switch r.Kind {
	case nodeproto.ReportEffect, nodeproto.ReportPublishedHead, nodeproto.ReportQuestion, nodeproto.ReportAnswerAck,
		nodeproto.ReportMessageAck, nodeproto.ReportTurnUsage, nodeproto.ReportFinished, nodeproto.ReportExited,
		nodeproto.ReportStopped:
		return true
	default:
		return false
	}
}

// held says a report waits in the outbox behind its Dispatch's start, which the control plane has not acknowledged:
// order is kept through the acknowledgement, not only the send (Omnara's report_outbox.go blocks a process's later
// reports behind an unsettled one; review round 1 of PR #1467). It is sent once the start is settled (release),
// or replayed after a reconnect.
func (d *Daemon) held(ctx context.Context, r nodeproto.Report) bool {
	if waitsForStart(r) {
		pending, err := d.db.StartPending(ctx, r.DispatchID)
		if err != nil {
			d.logger.WarnContext(ctx, "could not read whether a start is pending; the report waits for the next replay",
				slog.String("event", "node.report_held"), slog.String("dispatch_id", r.DispatchID),
				slog.String("error", err.Error()))

			return true
		}

		if pending {
			return true
		}
	}

	d.mu.Lock()
	across := d.asksAcrossEpochs
	d.mu.Unlock()

	if !across || !waitsForReattach(r) {
		return false
	}

	pending, err := d.db.ReattachPending(ctx, r.DispatchID)
	if err != nil {
		d.logger.WarnContext(ctx, "could not read whether a reattach is pending; the report waits for the next replay",
			slog.String("event", "node.report_held"), slog.String("dispatch_id", r.DispatchID),
			slog.String("error", err.Error()))

		return true
	}

	return pending
}

// waitsForReattach says a durable report of a Dispatch waits in the outbox behind its Dispatch's queued reattach that
// was not answered yet, and goes once the answer moved it to the new epoch (issue #1553, Q1 and Q2): sent at the old
// epoch, it would be refused as stale. It holds only when the control plane said asks_across_epochs (Q6). From: the
// start hold (#1444, waitsForStart).
func waitsForReattach(r nodeproto.Report) bool {
	return r.Kind == nodeproto.ReportQuestion ||
		r.Kind == nodeproto.ReportAnswerAck ||
		r.Kind == nodeproto.ReportMessageAck
}

// withdrawn says a queued question's ask was withdrawn, checked just before it is sent: it is taken out of the
// outbox and never sent (issue #1553, Q4; the owner's rule on that issue). A question already sent stays with the
// control plane (the design's "left out": a report that cancels a kept question is a protocol change).
func (d *Daemon) withdrawn(ctx context.Context, r nodeproto.Report) bool {
	if r.Kind != nodeproto.ReportQuestion || d.runner == nil || !d.runner.Withdrawn(r.DispatchID, r.ReportID) {
		return false
	}

	d.logger.InfoContext(ctx, "a withdrawn question is not sent",
		slog.String("event", "node.question_withdrawn"), slog.String("dispatch_id", r.DispatchID),
		slog.String("report_id", r.ReportID))

	if err := d.db.DropQuestion(ctx, r.DispatchID, r.ReportID); err != nil {
		d.logger.WarnContext(ctx, "could not take a withdrawn question out of the outbox",
			slog.String("event", "node.question_withdrawn"), slog.String("dispatch_id", r.DispatchID),
			slog.String("error", err.Error()))
	}

	return true
}

// QuestionReportID is the report id of the question a worker asked as bridge question seq: derived from what the
// report is, so a relay repeated after a restart gives the same one (issue #1553, Q5; Orca's
// worker-turn-stop-report.ts:325-331 derives its report ids, and #1497 the final report's).
func QuestionReportID(dispatchID string, seq int) string {
	return "rep_" + dispatchID + "_q" + strconv.Itoa(seq)
}

// TurnUsageReportID is the report id of a Dispatch's turn's usage (issue #2118): the same each time the turn is
// reported, as QuestionReportID is for a question.
func TurnUsageReportID(dispatchID string, turn int) string {
	return "rep_" + dispatchID + "_u" + strconv.Itoa(turn)
}

// QuestionSeq is the bridge question a report id of QuestionReportID names, if it is one of the Dispatch's.
func QuestionSeq(dispatchID, reportID string) (int, bool) {
	rest, ok := strings.CutPrefix(reportID, "rep_"+dispatchID+"_q")
	if !ok {
		return 0, false
	}

	seq, err := strconv.Atoi(rest)
	if err != nil || seq < 0 || strconv.Itoa(seq) != rest {
		return 0, false
	}

	return seq, true
}

// sendDurable sends a queued report unless it waits for its Dispatch's start or reattach, was moved on since this copy
// was taken, or is a question the worker withdrew.
func (d *Daemon) sendDurable(ctx context.Context, r nodeproto.Report) {
	if !d.held(ctx, r) && !d.superseded(ctx, r) && !d.withdrawn(ctx, r) {
		d.sendReport(r)
	}
}

// superseded says a copy of a question or an answer-ack no longer is the row the outbox holds: a reattach's answer
// moved the row to a later epoch after the copy was queued (issue #1553, Q1), or the report was settled. The row is
// sent by the path that moved it, or by the next replay, so the copy at the old epoch is never sent: refused as stale,
// it would end the worker's ask and settle the row the control plane keeps at the new epoch (review round 1 of PR
// #1722). It is read after held, so a reattach that was pending then holds the copy, and one answered since has moved
// the row before this read: the reattach's answer moves the rows and makes itself stale in one transaction. A queued
// message stamped with an older epoch is not acted on once a newer one is held (Nomad client.go updateAlloc's
// AllocModifyIndex check; Omnara report_outbox.go skips on replay what the local state says is settled), as
// staleReattach does.
func (d *Daemon) superseded(ctx context.Context, r nodeproto.Report) bool {
	if !waitsForReattach(r) {
		return false
	}

	stored, err := d.db.Report(ctx, r.ReportID)
	if errors.Is(err, statedb.ErrNotFound) {
		return true
	}

	if err != nil {
		d.logger.WarnContext(ctx, "could not read a queued report; it waits for the next replay",
			slog.String("event", "node.report_held"), slog.String("dispatch_id", r.DispatchID),
			slog.String("error", err.Error()))

		return true
	}

	return stored.Epoch != r.Epoch
}

// release sends the reports of a Dispatch that waited for its start, now settled, in the order queued.
func (d *Daemon) release(ctx context.Context, dispatchID string) error {
	pending, err := d.db.Pending(ctx)
	if err != nil {
		return err
	}

	for _, r := range pending {
		if r.DispatchID == dispatchID && waitsForStart(r) {
			d.sendDurable(ctx, r)
		}
	}

	return nil
}

func reportMessage(r nodeproto.Report, parts bool) (nodeproto.Message, error) {
	if !parts {
		r = oneQuestionOf(r)
	}

	return nodeproto.Encode(nodeproto.TypeReport, r)
}

// oneQuestionOf is a question or a final report's Gate as a control plane that did not say at hello that it keeps
// several decisions takes it (issue #1219): folded into one by Ask.OneQuestion, so nothing is lost there. The
// capability is the connection's, not the offer's: a Dispatch offered by a later control plane may report to an
// earlier one after a reconnect (review of PR #1228). The outbox keeps the report as the worker made it, so a later
// control plane is sent it whole.
func oneQuestionOf(r nodeproto.Report) nodeproto.Report {
	switch r.Kind {
	case nodeproto.ReportQuestion:
		var a nodeproto.Ask
		if json.Unmarshal(r.Payload, &a) != nil || !needsFolding(a) {
			return r
		}

		if raw, err := json.Marshal(a.OneQuestion()); err == nil {
			r.Payload = raw
		}
	case nodeproto.ReportFinished:
		var f nodeproto.Finished
		if json.Unmarshal(r.Payload, &f) != nil || f.Gate == nil || !needsFolding(*f.Gate) {
			return r
		}

		folded := f.Gate.OneQuestion()
		f.Gate = &folded

		if raw, err := json.Marshal(f); err == nil {
			r.Payload = raw
		}
	}

	return r
}

// needsFolding reports whether a question holds what a control plane before issue #1219 does not keep.
func needsFolding(a nodeproto.Ask) bool {
	if a.Header != "" || len(a.More) > 0 {
		return true
	}

	for _, o := range a.Options {
		if o.Description != "" {
			return true
		}
	}

	return false
}

// submit queues a durable report in the outbox and sends it.
func (d *Daemon) submit(ctx context.Context, r nodeproto.Report) error {
	if r.ReportID == "" {
		r.ReportID = d.newID("rep")
	}

	if err := d.db.Enqueue(ctx, r); err != nil {
		return err
	}

	d.sendDurable(ctx, r)

	return nil
}

// ephemeralReport sends a report that is not worth resending (a heartbeat); its answer is still handled.
func (d *Daemon) ephemeralReport(r nodeproto.Report) {
	r.ReportID = d.newID("rep")

	d.mu.Lock()
	d.ephemeral[r.ReportID] = r
	d.mu.Unlock()

	d.sendReport(r)
}

func readLoop(ctx context.Context, conn *websocket.Conn, in chan<- nodeproto.Message) error {
	for {
		readCtx, cancel := context.WithTimeout(ctx, nodeproto.ReadTimeout)

		var msg nodeproto.Message

		err := wsjson.Read(readCtx, conn, &msg)

		cancel()

		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // the session ended; not a failure
			}

			return fmt.Errorf("reading from the control plane: %w", err)
		}

		select {
		case in <- msg:
		case <-ctx.Done():
			return nil
		}
	}
}

func writeLoop(ctx context.Context, conn *websocket.Conn, out <-chan nodeproto.Message) error {
	ping := time.NewTicker(nodeproto.PingEvery)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ping.C:
			pingCtx, cancel := context.WithTimeout(ctx, nodeproto.PingTimeout)
			err := conn.Ping(pingCtx)

			cancel()

			if err != nil && ctx.Err() == nil {
				return fmt.Errorf("ping: %w", err)
			}
		case msg := <-out:
			writeCtx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := wsjson.Write(writeCtx, conn, msg)

			cancel()

			if err != nil {
				if ctx.Err() != nil {
					return nil
				}

				return fmt.Errorf("writing to the control plane: %w", err)
			}
		}
	}
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding %T: %v", v, err))
	}

	return raw
}

// phoneState is the phone's state as hello and a heartbeat say it; nil for a node without one.
func (d *Daemon) phoneState() *nodeproto.DeviceState {
	if d.cfg.Phone == nil {
		return nil
	}

	st := d.cfg.Phone.Status()

	return &st
}

// currentRuntimes are the agent CLIs found last.
func (d *Daemon) currentRuntimes() []nodeproto.RuntimeInfo {
	d.runtimesMu.Lock()
	defer d.runtimesMu.Unlock()

	return slices.Clone(d.runtimes)
}

// changedRuntimes finds the agent CLIs again when the tools installed are not the ones they were last found with,
// and returns them when they changed; nil otherwise (issue #107).
func (d *Daemon) changedRuntimes(ctx context.Context, tools *[]nodeproto.ToolState) *[]nodeproto.RuntimeInfo {
	if d.cfg.FindRuntimes == nil || tools == nil {
		return nil
	}

	d.runtimesMu.Lock()
	same := slices.Equal(d.foundWith, *tools)
	d.runtimesMu.Unlock()

	if same {
		return nil
	}

	found := d.cfg.FindRuntimes(ctx, *tools)

	d.runtimesMu.Lock()
	defer d.runtimesMu.Unlock()

	d.foundWith = slices.Clone(*tools)
	if slices.Equal(found, d.runtimes) {
		return nil
	}

	d.runtimes = found

	return &found
}
