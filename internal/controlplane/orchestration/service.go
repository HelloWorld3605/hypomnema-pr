package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/githubstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/storeutil"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/userstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Service performs the named operations on the orchestration state.
type Service struct {
	db     *sql.DB
	readDB *sql.DB
	clock  platform.Clock
	newID  func(prefix string) string
	// random returns a number in [0, 1) for the back-off jitter.
	random func() float64
	// notify wakes event readers after each commit.
	notify     *notifier
	signalOrch func()
	// botTokens are the keys of the pi processes running now (issue #260),
	// kept in memory only.
	botTokens *botTokens
	// users is the domain store of the web's users (issue #404).
	users *userstore.Store
	// memories is the domain store of the agents' and the owner's memories.
	memories *memorystore.Store
	// channels is the domain store of the Lark Channels.
	channels *channelstore.Store
	// routines is the domain store of the Routines, their runs and grants.
	routines *routinestore.Store
	// meetings is the domain store of the meetings (issue #721).
	meetings *meetingstore.Store
	// github is the domain store of the owner's GitHub App (issue #1262).
	github *githubstore.Store
	// inbox is the domain store of the Inbox's to-dos (issue #845).
	inbox *inboxstore.Store
	// profiles is the domain store of the profiles, the role routing, and the
	// providers and models they name (issue #1241).
	profiles *profilestore.Store
	// alerting is the domain store of the alerting layer's findings, stored answers and sources (issue #1757).
	alerting *alertingstore.Store
	// gatewayKeys revokes the gateway keys of what ends here (issues #405, #996).
	gatewayKeys GatewayKeys
	// shareVault keeps the sealed copies of share links' tokens (issue #996); nil keeps none.
	shareVault ShareVault
	// shareViews are the openings of links not written yet (issue #996).
	shareViews *shareViews
	// mask hides the vault's values agents read in the chat messages and events kept here (issue #1785); nil hides
	// none.
	mask *secretmask.Masker
	// destroyUnusedMaskVersions removes vault envelopes after the output records that kept them are gone.
	destroyUnusedMaskVersions func(context.Context, *sql.Tx, int64) error
	// checkpointRPC asks connected nodes to diff or restore hidden worktree checkpoints (issue #1980).
	checkpointRPC CheckpointRPC
	// worktreeDiffRPC asks connected nodes for Task worktree diffs against base branch or HEAD (issue #1981).
	worktreeDiffRPC WorktreeDiffRPC
}

// GatewayKeys revokes the model gateway's keys of what orchestration ends, in the transaction tx that ends it,
// without beginning one: the model gateway owns that table and writes it with its own queries
// (modelgateway.Revocations), as vault.Referrers lets the vault ask orchestration without importing it. Each ends
// the children of a credential or a record with it (issue #996), as Orca revokes a device's children recursively
// (runtime-rpc-mobile-devices.ts) and Omnara a machine's daemon tokens with the machine
// (executionstore/machine_lifecycle_store.go).
type GatewayKeys interface {
	// RevokeDeletedChatKeysTx ends a deleted chat's keys, which lose the chat (issues #405, #484).
	RevokeDeletedChatKeysTx(ctx context.Context, tx *sql.Tx, chatID string, now int64) error
	// RevokeBotKeysTx ends a deleted Bot's keys.
	RevokeBotKeysTx(ctx context.Context, tx *sql.Tx, botID string, now int64) error
	// RevokeCoordinatorKeysTx ends the keys of the chats whose pi runs under a revoked coordinator token and of
	// the Dispatches of the Runs it created.
	RevokeCoordinatorKeysTx(ctx context.Context, tx *sql.Tx, tokenID string, now int64) error
	// RevokeNodeKeysTx ends the keys of a removed node's Dispatches.
	RevokeNodeKeysTx(ctx context.Context, tx *sql.Tx, nodeID string, now int64) error
}

// WithGatewayKeys gives the Service the gateway's revocations. Without them, ending a chat, a Bot, a coordinator
// token or a node touches no gateway key: a Service made without the gateway has made none.
func WithGatewayKeys(k GatewayKeys) ServiceOption {
	return func(s *Service) { s.gatewayKeys = k }
}

// WithSecretMask hides the values an agent read from the vault in what is kept here of agents' output: chat
// messages, the owner's messages queued for a chat and the events (issue #1785), as GitHub Actions masks a job's
// secrets in its log.
func WithSecretMask(m *secretmask.Masker) ServiceOption {
	return func(s *Service) { s.mask = m }
}

// WithVaultMaskVersionCleanup runs the vault's destruction step in the output retention transaction.
func WithVaultMaskVersionCleanup(destroy func(context.Context, *sql.Tx, int64) error) ServiceOption {
	return func(s *Service) { s.destroyUnusedMaskVersions = destroy }
}

// WithReadDB gives the Service a separate read-only pool for WAL concurrency
// (issue #1895). Nil falls back to the writer database.
func WithReadDB(db *sql.DB) ServiceOption {
	return func(s *Service) {
		if db != nil {
			s.readDB = db
		}
	}
}

// ShareVault keeps a sealed copy of each share link's token, so the owner can read a link again while only its
// SHA-256 finds it (issue #996), as an owner-made gateway key's value is kept (modelgateway key_values.go). The
// control plane's wiring gives the vault's (vault.Copies): orchestration never imports the vault.
type ShareVault interface {
	// Ready says whether the vault can seal here: it is configured.
	Ready() bool
	// SealTx keeps value under name in tx and returns the version's id; "" when no vault is configured.
	SealTx(ctx context.Context, tx *sql.Tx, name, value string, now int64) (string, error)
	// Open returns the value kept under a version; "" when the vault cannot open it here (not configured, or its
	// root key is gone).
	Open(ctx context.Context, versionID string) (string, error)
	// DeleteTx removes the secret of a version in tx.
	DeleteTx(ctx context.Context, tx *sql.Tx, versionID string) error
}

// WithShareVault gives the Service the vault that keeps share links' tokens, once the vault is made: the vault is
// made after the Service, which it asks what refers to a secret. Without one, a link's token is kept only hashed and
// cannot be read again.
func (s *Service) WithShareVault(v ShareVault) *Service {
	s.shareVault = v

	return s
}

// New returns a Service over an opened, migrated database. The clock and id
// generator are passed in so tests control time and ids.
func New(db *sql.DB, clock platform.Clock, newID func(prefix string) string, opts ...ServiceOption) *Service {
	s := &Service{
		db: db, readDB: db, clock: clock, newID: newID, random: rand.Float64, notify: newNotifier(),
		botTokens: newBotTokens(), shareViews: newShareViews(),
	}
	s.signalOrch = s.notify.signalFor(TopicOrchestration)
	for _, o := range opts {
		o(s)
	}

	s.users = userstore.New(s.db, s.clock, s.newID, s.notify.signalFor(TopicUsers)).WithReadDB(s.readDB)
	s.memories = memorystore.New(s.db, s.clock, s.notify.signalFor(TopicMemories)).WithReadDB(s.readDB)
	s.channels = channelstore.New(s.db, s.clock, s.notify.signalFor(TopicChannels)).WithReadDB(s.readDB)
	s.routines = routinestore.New(s.db, s.clock, s.newID, s.notify.signalFor(TopicRoutines)).WithReadDB(s.readDB)
	s.meetings = meetingstore.New(s.db, s.clock, s.newID, s.notify.signalFor(TopicMeetings)).WithReadDB(s.readDB)
	s.github = githubstore.New(s.db, s.clock, s.notify.signalFor(TopicGitHub)).WithReadDB(s.readDB)
	s.inbox = inboxstore.New(s.db, s.clock, s.newID, s.notify.signalFor(TopicInbox)).WithReadDB(s.readDB).
		WithWaker(inboxWaker{s}).WithMainBot(DefaultBotID).WithOnCreated(s.onInboxItemCreated)
	s.profiles = profilestore.New(s.db, s.clock, s.newID, s.notify.signalFor(TopicProfiles)).WithReadDB(s.readDB).
		WithPlacement(profilePlacement{s})
	s.alerting = alertingstore.New(s.db, s.clock, s.newID, s.notify.signalFor(TopicAlerting)).WithReadDB(s.readDB)

	return s
}

// Users returns the store of the web's users and sessions, over the same
// connection and clock, waking the same event readers.
func (s *Service) Users() *userstore.Store { return s.users }

// Memories returns the store of the agents' memories and the one about the
// owner, over the same connection and clock, waking the same event readers.
func (s *Service) Memories() *memorystore.Store { return s.memories }

// Channels returns the store of the Lark Channels, who may talk through them,
// their chats, groups and question cards, over the same connection and clock,
// waking the same event readers.
func (s *Service) Channels() *channelstore.Store { return s.channels }

// Routines returns the store of the Routines, their runs and the grants the
// owner gave them, over the same connection, clock and ids, waking the same
// event readers. Starting and ending a run, which writes chats and
// approvals too, stays here (RunRoutineNow, ClaimDueRoutines,
// FinishRoutineRun).
func (s *Service) Routines() *routinestore.Store { return s.routines }

// Alerting returns the store of the alerting layer's findings, a cost source's stored answers and the sources'
// settings (issue #1757), over the same connection, clock and ids, waking the same event readers.
func (s *Service) Alerting() *alertingstore.Store { return s.alerting }

// Meetings returns the store of the meetings, their transcripts and notes (issue #721), over the same connection,
// clock and ids, waking the same event readers.
func (s *Service) Meetings() *meetingstore.Store { return s.meetings }

// GitHub returns the store of the owner's GitHub App's installations, deliveries and waited CI (issue #1262), over
// the same connection and clock.
func (s *Service) GitHub() *githubstore.Store { return s.github }

// Inbox returns the store of the Inbox's to-dos and their history (issue #845), over the same connection, clock and
// ids, waking the same event readers.
func (s *Service) Inbox() *inboxstore.Store { return s.inbox }

// write runs fn in one transaction and wakes event readers after the commit.
func (s *Service) write(ctx context.Context, fn func(q *store.Queries, now int64) error) error {
	return storeutil.Write(ctx, s.db, s.clock, s.signalOrch, fn)
}

// writeTx is write for a step that another package's tables take part in.
func (s *Service) writeTx(ctx context.Context, fn func(tx *sql.Tx, q *store.Queries, now int64) error) error {
	return storeutil.WriteTx(ctx, s.db, s.clock, s.signalOrch, fn)
}

func (s *Service) read() *store.Queries {
	return store.New(s.readDB)
}

// CreateRun records a new objective from the owner or a coordinator.
func (s *Service) CreateRun(ctx context.Context, nr NewRun) (Run, error) {
	return s.CreateRunOnce(ctx, Once{}, nr)
}

// CreateRunOnce is CreateRun with an idempotency key.
func (s *Service) CreateRunOnce(ctx context.Context, o Once, nr NewRun) (Run, error) {
	return s.createRunOnce(ctx, o, nr, "")
}

// CreateChatRunOnce creates a Run for a supervised chat, choosing the main Bot's main chat when none is named.
func (s *Service) CreateChatRunOnce(ctx context.Context, o Once, nr NewRun, coordinator string) (Run, error) {
	if coordinator == "" {
		return Run{}, fmt.Errorf("%w: no coordinator token is configured for chats", ErrConflict)
	}

	return s.createRunOnce(ctx, o, nr, coordinator)
}

func (s *Service) createRunOnce(ctx context.Context, o Once, nr NewRun, coordinator string) (Run, error) {
	objective, createdBy := nr.Objective, nr.CreatedBy
	if strings.TrimSpace(objective) == "" || createdBy == "" {
		return Run{}, fmt.Errorf("%w: a run needs an objective and its creator", ErrInvalid)
	}

	var id string

	asked := nr

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		var err error

		id, err = once(ctx, q, now, o, "runs.create", nr, func() (string, error) {
			var (
				repo githost.Repo
				base string
			)

			if nr.Repo != "" {
				resolved, registeredBase, err := s.resolveRepo(ctx, q, nr.Repo)
				if err != nil {
					return "", err
				}

				repo, base = resolved, or(nr.Base, or(registeredBase, DefaultBase))
			}

			// The chat is chosen once the repository is known: the Bot that owns it may take the Run (issue #1334).
			route, err := s.routeRun(ctx, q, now, &nr, repo, coordinator)
			if err != nil {
				return "", err
			}

			var bot *Bot

			if nr.Bot != "" {
				b, found, err := botIfAny(ctx, q, nr.Bot)
				if err != nil {
					return "", err
				}

				if !found {
					return "", fmt.Errorf("%w: bot %s", ErrNotFound, nr.Bot)
				}

				bot = &b
			}

			uses, err := runUses(ctx, q, nr.Uses, nr.CoordinatorTokenID != "", bot)
			if err != nil {
				return "", err
			}

			id := s.newID("run")

			if err := q.InsertRun(ctx, store.InsertRunParams{
				Uses: joinUses(uses),
				ID:   id, Objective: objective, CreatedBy: createdBy, Repo: nullString(repo.Path),
				RepoHost: nullString(repo.Host), Base: nullString(base),
				CoordinatorTokenID: nullString(nr.CoordinatorTokenID), ChatID: nullString(nr.ChatID),
				Bot: nullString(nr.Bot), RoutedBy: nullString(string(route.by)), Now: now,
			}); err != nil {
				return "", fmt.Errorf("inserting run: %w", err)
			}

			if err := tellRouted(ctx, q, now, id, repo, route, nr.ChatID, nr.Bot); err != nil {
				return "", err
			}

			return id, emit(ctx, q, now, event{
				kind: EventRunCreated, run: id, payload: map[string]any{"created_by": createdBy},
			})
		})
		if err != nil || o.Key == "" {
			return err
		}

		return sameRoute(ctx, q, o, asked, id)
	})
	if err != nil {
		return Run{}, fmt.Errorf("creating a run: %w", err)
	}

	return s.GetRun(ctx, id)
}

// ListRuns returns Runs newest first, a page at a time. The limit defaults
// to RunPageDefault and is capped at RunPageMax.
func (s *Service) ListRuns(ctx context.Context, f RunFilter, after *RunCursor, limit int) (RunPage, error) {
	if limit <= 0 {
		limit = RunPageDefault
	}

	limit = min(limit, RunPageMax)

	p := store.ListRunsParams{Status: string(f.Status), ChatID: f.ChatID, Lim: int64(limit) + 1}
	if after != nil {
		p.HasCursor, p.CursorAt, p.CursorID = 1, after.CreatedAt.UnixMilli(), after.ID
	}

	rows, err := s.read().ListRuns(ctx, p)
	if err != nil {
		return RunPage{}, fmt.Errorf("listing runs: %w", err)
	}

	page := RunPage{Runs: make([]Run, 0, min(len(rows), limit))}
	for _, r := range rows[:min(len(rows), limit)] {
		run := runFromRow(r.Run)
		run.Bot = r.Bot
		if run.Status == RunOpen {
			run.ReviewStall, err = activeReviewStall(ctx, s.read(), run.ID)
			if err != nil {
				return RunPage{}, err
			}
		}
		page.Runs = append(page.Runs, run)
	}

	if len(rows) > limit {
		last := page.Runs[len(page.Runs)-1]
		page.Next = &RunCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}

	return page, nil
}

// GetRun returns one Run with the Bot of its chat.
func (s *Service) GetRun(ctx context.Context, id string) (Run, error) {
	row, err := s.read().GetRunWithBot(ctx, id)
	if err != nil {
		return Run{}, notFound(err, "run", id)
	}

	run := runFromRow(row.Run)
	run.Bot = row.Bot
	if run.Status == RunOpen {
		run.ReviewStall, err = activeReviewStall(ctx, s.read(), id)
		if err != nil {
			return Run{}, err
		}
	}

	return run, nil
}

// FinishRun closes a Run whose Tasks have all ended.
func (s *Service) FinishRun(ctx context.Context, id string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		open, err := q.CountUnfinishedTasks(ctx, store.CountUnfinishedTasksParams{RunID: id, Statuses: unfinished()})
		if err != nil {
			return fmt.Errorf("counting unfinished tasks: %w", err)
		}

		if open > 0 {
			return fmt.Errorf("%w: run %s has %d unfinished tasks", ErrConflict, id, open)
		}

		return s.transitionRun(ctx, q, now, id, RunOpen, RunFinished)
	})
}

// CancelRun cancels a Run and every Task in it that has not ended. A Task
// whose Dispatch may still be running is canceled once that Dispatch stops
// (Omnigent's _best_effort_stop walks every running worker the same way).
func (s *Service) CancelRun(ctx context.Context, id string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := s.transitionRun(ctx, q, now, id, RunOpen, RunCanceled); err != nil {
			return err
		}

		ids, err := q.ListUnfinishedTaskIDs(ctx, store.ListUnfinishedTaskIDsParams{RunID: id, Statuses: unfinished()})
		if err != nil {
			return fmt.Errorf("listing the run's tasks: %w", err)
		}

		for _, t := range ids {
			// An earlier Task's cancel may have ended this one already.
			task, err := q.GetTask(ctx, t)
			if err != nil {
				return notFound(err, "task", t)
			}

			if TaskStatus(task.Status).terminal() {
				continue
			}

			if err := s.cancelTask(ctx, q, now, t); err != nil {
				return err
			}
		}

		return nil
	})
}

// CreateTasks adds Tasks to an open Run in one transaction. A dependency must
// be an earlier Task of the same call or a Task already in the Run, so no
// cycle can be built (as Orca's task-store.ts). A Task starts ready when every
// dependency succeeded, blocked when one failed or was canceled, and pending
// otherwise.
func (s *Service) CreateTasks(ctx context.Context, runID string, tasks []NewTask) ([]Task, error) {
	return s.CreateTasksOnce(ctx, Once{}, runID, tasks)
}

// CreateTasksOnce is CreateTasks with an idempotency key.
func (s *Service) CreateTasksOnce(ctx context.Context, o Once, runID string, tasks []NewTask) ([]Task, error) {
	if len(tasks) == 0 {
		return nil, fmt.Errorf("%w: no tasks", ErrInvalid)
	}

	var ids []string

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		var err error

		ids, err = once(ctx, q, now, o, "tasks.create", struct {
			RunID string
			Tasks []NewTask
		}{runID, tasks}, func() ([]string, error) {
			return s.insertTasks(ctx, q, now, runID, tasks)
		})

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("creating tasks: %w", err)
	}

	out := make([]Task, 0, len(ids))

	for _, id := range ids {
		t, err := s.GetTask(ctx, id)
		if err != nil {
			return nil, err
		}

		out = append(out, t)
	}

	return out, nil
}

func (s *Service) insertTasks(ctx context.Context, q *store.Queries, now int64, runID string, tasks []NewTask,
) ([]string, error) {
	run, err := q.GetRun(ctx, runID)
	if err != nil {
		return nil, notFound(err, "run", runID)
	}

	if RunStatus(run.Status) != RunOpen {
		return nil, fmt.Errorf("%w: run %s is %s", ErrConflict, runID, run.Status)
	}

	position, err := q.NextTaskPosition(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("reading the next task position: %w", err)
	}

	ids := make([]string, 0, len(tasks))
	byRef := map[string]string{}
	status := map[string]depState{}

	for i, nt := range tasks {
		if nt.Profile == "" {
			nt.Profile = profilestore.DefaultProfile
		}
		nt.Kind = or(nt.Kind, "broad")

		if err := validNewTask(nt, byRef); err != nil {
			return nil, err
		}

		vendor, err := taskAuthor(ctx, q, run, nt)
		if err != nil {
			return nil, err
		}
		if err := checkTaskProfile(ctx, q, nt, vendor); err != nil {
			return nil, err
		}
		if err := reviewUnderway(ctx, q, nt); err != nil {
			return nil, err
		}
		if nt.Spec, err = reviewedHead(ctx, q, nt); err != nil {
			return nil, err
		}

		deps, err := resolveDeps(ctx, q, runID, nt.DependsOn, byRef, status)
		if err != nil {
			return nil, err
		}

		branches, err := resolveBranches(ctx, q, run, nt)
		if err != nil {
			return nil, err
		}

		id := s.newID("tsk")
		st, reason := initialStatus(deps, status)

		if err := q.InsertTask(ctx, store.InsertTaskParams{
			ID: id, RunID: runID, Position: position + int64(i), Profile: nt.Profile, Spec: nt.Spec,
			Kind: nt.Kind, AuthorVendor: vendor,
			Runtime: nullString(nt.Runtime), Model: nullString(nt.Model), Effort: nullString(nt.Effort),
			Status: string(st), BlockedReason: nullString(string(reason)), Now: now,
			Continues: nullString(branches.continues), PushBranch: nullString(branches.push),
			StartFrom: nullString(branches.start), PrBase: nullString(branches.prBase),
		}); err != nil {
			return nil, fmt.Errorf("inserting task %q: %w", nt.Ref, err)
		}

		for _, dep := range deps {
			if err := q.InsertTaskDep(ctx, store.InsertTaskDepParams{TaskID: id, DependsOn: dep}); err != nil {
				return nil, fmt.Errorf("inserting a dependency of %q: %w", nt.Ref, err)
			}
		}

		if err := emit(ctx, q, now, event{
			kind: EventTaskCreated, run: runID, task: id,
			payload: map[string]any{"status": string(st), "reason": string(reason)},
		}); err != nil {
			return nil, err
		}

		byRef[nt.Ref] = id
		status[id] = depState{st, reason}
		ids = append(ids, id)
	}

	if err := s.inbox.CloseRunReviewStallsTx(ctx, q, now, runID, "New work was added to the Run."); err != nil {
		return nil, err
	}

	return ids, nil
}

func validNewTask(nt NewTask, byRef map[string]string) error {
	switch {
	case !profilestore.ValidTaskKind(nt.Kind):
		return fmt.Errorf("%w: task kind must be broad, narrow or quick", ErrInvalid)
	case nt.Ref == "":
		return fmt.Errorf("%w: a task needs a ref", ErrInvalid)
	case byRef[nt.Ref] != "":
		return fmt.Errorf("%w: ref %q is used twice", ErrInvalid, nt.Ref)
	case strings.TrimSpace(nt.Spec) == "":
		return fmt.Errorf("%w: task %q needs a spec", ErrInvalid, nt.Ref)
	default:
		return nil
	}
}

// resolveDeps turns refs and ids into Task ids of the same Run, recording the
// status of Tasks already stored.
func resolveDeps(ctx context.Context, q *store.Queries, runID string, refs []string,
	byRef map[string]string, status map[string]depState,
) ([]string, error) {
	seen := map[string]bool{}

	var deps []string

	for _, ref := range refs {
		id, ok := byRef[ref]
		if !ok {
			t, err := q.GetTask(ctx, ref)
			if err != nil || t.RunID != runID {
				return nil, fmt.Errorf("%w: dependency %q is not an earlier task of this call or of run %s",
					ErrInvalid, ref, runID)
			}

			id = t.ID
			status[id] = depState{TaskStatus(t.Status), BlockedReason(t.BlockedReason.String)}
		}

		if !seen[id] {
			seen[id] = true
			deps = append(deps, id)
		}
	}

	return deps, nil
}

// depState is what CreateTasks knows about a dependency.
type depState struct {
	status TaskStatus
	reason BlockedReason
}

// neverSucceeds reports whether a dependency can no longer succeed.
func (d depState) neverSucceeds() bool {
	return d.status == TaskFailed || d.status == TaskCanceled ||
		(d.status == TaskBlocked && d.reason == BlockedDependencyFailed)
}

func initialStatus(deps []string, status map[string]depState) (TaskStatus, BlockedReason) {
	ready := true

	for _, d := range deps {
		switch {
		case status[d].neverSucceeds():
			return TaskBlocked, BlockedDependencyFailed
		case status[d].status != TaskSucceeded:
			// Pending, ready, running, or blocked by a Gate or an unknown Dispatch: it may still succeed.
			ready = false
		}
	}

	if ready {
		return TaskReady, BlockedNone
	}

	return TaskPending, BlockedNone
}

// GetTask returns one Task.
func (s *Service) GetTask(ctx context.Context, id string) (Task, error) {
	row, err := s.read().GetTask(ctx, id)
	if err != nil {
		return Task{}, notFound(err, "task", id)
	}

	return taskFromRow(row), nil
}

// ChatWorktree is where a Task of a chat's Runs works: the worktree of its
// newest Conversation, on that Conversation's node (issue #255).
type ChatWorktree struct {
	TaskID   string
	RunID    string
	Profile  string
	Spec     string
	Status   TaskStatus
	NodeID   string
	NodeName string
	Worktree string
}

// ChatWorktrees lists the worktrees of a chat's Tasks, oldest Run first, a
// Run's Tasks in order. A Task that never ran has none.
func (s *Service) ChatWorktrees(ctx context.Context, chatID string) ([]ChatWorktree, error) {
	rows, err := s.read().ListChatWorktrees(ctx, sql.NullString{String: chatID, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("listing a chat's worktrees: %w", err)
	}

	out := make([]ChatWorktree, 0, len(rows))
	for _, r := range rows {
		out = append(out, ChatWorktree{
			TaskID: r.TaskID, RunID: r.RunID, Profile: r.Profile, Spec: r.Spec, Status: TaskStatus(r.Status),
			NodeID: r.NodeID, NodeName: r.NodeName, Worktree: r.Worktree,
		})
	}

	return out, nil
}

// ListTasks returns a Run's Tasks in creation order.
func (s *Service) ListTasks(ctx context.Context, runID string) ([]Task, error) {
	rows, err := s.read().ListTasksByRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("listing tasks: %w", err)
	}

	out := make([]Task, 0, len(rows))
	for _, r := range rows {
		out = append(out, taskFromRow(r))
	}

	return out, nil
}

// completeTask records a Task's success and makes ready every dependent whose
// dependencies have now all succeeded, in the same transaction (Orca's
// promoteReadyTasks).
func (s *Service) completeTask(ctx context.Context, q *store.Queries, now int64, id, result string) error {
	current, event, err := moveTask(ctx, q, now, id, TaskSucceeded, BlockedNone, result)
	if err != nil {
		return err
	}
	review, err := reviewAfterTask(ctx, q, now, current, result)
	if err != nil {
		return err
	}
	if review.TaskID != "" {
		event.payload["review"] = review
	}
	if review.WaitingForOwner {
		item, err := s.reportReviewStall(ctx, q, now, current, review, result)
		if err != nil {
			return err
		}
		if item != "" {
			event.payload["review_inbox_item"] = item
		}
	}
	if err := keepNoReview(ctx, q, now, current); err != nil {
		return err
	}
	if err := emit(ctx, q, now, event); err != nil {
		return err
	}

	ready, err := q.ListUnblockedDependents(ctx, id)
	if err != nil {
		return fmt.Errorf("listing dependents: %w", err)
	}

	for _, dep := range ready {
		if err := transitionTask(ctx, q, now, dep, TaskReady, BlockedNone, ""); err != nil {
			return err
		}
	}

	return nil
}

// failTask records that a Task failed for good, and blocks every Task that
// depends on it, directly or not. Orca leaves such dependents pending, so a
// run never converges; this departs from Orca on purpose.
func failTask(ctx context.Context, q *store.Queries, now int64, id, reason string) error {
	if err := transitionTask(ctx, q, now, id, TaskFailed, BlockedNone, reason); err != nil {
		return err
	}

	return blockDependents(ctx, q, now, id)
}

// cancelNow cancels a Task that has no Dispatch left running, closes its open
// Gate, and blocks its dependents.
func cancelNow(ctx context.Context, q *store.Queries, now int64, id string) error {
	if err := transitionTask(ctx, q, now, id, TaskCanceled, BlockedNone, ""); err != nil {
		return err
	}

	gates, err := q.CancelOpenGatesOfTask(ctx, store.CancelOpenGatesOfTaskParams{Now: now, TaskID: id})
	if err != nil {
		return fmt.Errorf("closing the gate of task %s: %w", id, err)
	}

	for _, g := range gates {
		if err := emitQuestion(ctx, q, now, EventQuestionCanceled,
			questionRef{id: g.ID, task: g.TaskID, run: g.RunID, dispatch: g.DispatchID},
			map[string]any{"mode": g.Mode, "reason": "task_canceled"}); err != nil {
			return err
		}
	}

	return blockDependents(ctx, q, now, id)
}

// CancelTask cancels a Task that has not ended. If its Dispatch may still be
// running, the Dispatch is asked to stop and the Task is canceled only once
// the stop is confirmed or the Dispatch otherwise settles, so no second worker
// starts while the first may still push (Orca's beginWorkerStop).
func (s *Service) CancelTask(ctx context.Context, id string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		return s.cancelTask(ctx, q, now, id)
	})
}

func (s *Service) cancelTask(ctx context.Context, q *store.Queries, now int64, id string) error {
	task, err := q.GetTask(ctx, id)
	if err != nil {
		return notFound(err, "task", id)
	}

	if TaskStatus(task.Status).terminal() {
		return fmt.Errorf("%w: task %s is %s", ErrConflict, id, task.Status)
	}

	d, err := q.ActiveDispatchOfTask(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return cancelNow(ctx, q, now, id)
	}

	if err != nil {
		return fmt.Errorf("reading the dispatch of task %s: %w", id, err)
	}

	if err := q.RequestTaskCancel(ctx, store.RequestTaskCancelParams{Now: now, ID: id}); err != nil {
		return fmt.Errorf("requesting the cancel of task %s: %w", id, err)
	}

	switch DispatchStatus(d.Status) {
	case DispatchQueued:
		// No node has it yet, so nothing can be running.
		return s.settle(ctx, q, now, d, DispatchCanceled, FailureNone, nil, nil, true)
	case DispatchStarting, DispatchRunning:
		return requestStop(ctx, q, now, d)
	default:
		// stopping, unknown, stop_unknown: the cancel applies when the Dispatch settles.
		return nil
	}
}

// summaryStopEnded is the result of a Dispatch whose unconfirmed stop the owner ended.
const summaryStopEnded = "The owner ended a stop that could not be confirmed; its worker may still run " +
	"(stop_unknown ended by the owner)."

// EndUnconfirmedStop is the owner's word on a Task whose worker's stop could not be confirmed (its Dispatch is
// stop_unknown): the Dispatch is canceled, as the coordinator's decision rather than the worker's, so its
// Conversation is closed, and the Task is canceled, never retried (issue #1548; owner, 2026-12-02). Abandoned is not
// used: it counts a failure and retries the Task (afterSettle), and a second worker could start while the first may
// still run. The caller checks that the owner asks.
func (s *Service) EndUnconfirmedStop(ctx context.Context, taskID string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		if _, err := q.GetTask(ctx, taskID); err != nil {
			return notFound(err, "task", taskID)
		}

		d, err := q.ActiveDispatchOfTask(ctx, taskID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: task %s has no stop waiting to be confirmed", ErrConflict, taskID)
		}

		if err != nil {
			return fmt.Errorf("reading the dispatch of task %s: %w", taskID, err)
		}

		if DispatchStatus(d.Status) != DispatchStopUnknown {
			return fmt.Errorf("%w: dispatch %s of task %s is %s; only a stop that could not be confirmed is ended",
				ErrConflict, d.ID, taskID, d.Status)
		}

		return s.settle(ctx, q, now, d, DispatchCanceled, FailureNone, &Result{Summary: summaryStopEnded}, nil, false)
	})
}

// ReopenTask gives a failed Task, or one blocked because its account needed a
// login, a new start: its failure count is reset, and the Tasks blocked only
// because of it go back to waiting (Orca resets its breaker the same way,
// failed-start-circuit-breaker.test.ts). A Task the provider refused for its
// safety policy reopens only when the owner asks (byOwner; issue #1413).
func (s *Service) ReopenTask(ctx context.Context, id string, byOwner bool) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		task, err := q.GetTask(ctx, id)
		if err != nil {
			return notFound(err, "task", id)
		}

		run, err := q.GetRun(ctx, task.RunID)
		if err != nil {
			return notFound(err, "run", task.RunID)
		}

		blocked := TaskStatus(task.Status) == TaskBlocked
		refused := blocked && BlockedReason(task.BlockedReason.String) == BlockedPolicyRefusal
		reopenable := TaskStatus(task.Status) == TaskFailed ||
			(blocked && BlockedReason(task.BlockedReason.String) == BlockedNeedsAuth) || (refused && byOwner)

		switch {
		case RunStatus(run.Status) != RunOpen:
			return fmt.Errorf("%w: run %s is %s", ErrConflict, run.ID, run.Status)
		case refused && !byOwner:
			return fmt.Errorf("%w: task %s was refused by its provider for its safety policy; only the owner reopens it",
				ErrConflict, id)
		case !reopenable:
			return fmt.Errorf("%w: task %s is %s; only a failed task or one that needs a login reopens",
				ErrConflict, id, task.Status)
		}

		if err := branchFree(ctx, q, pushBranchOf(task), id); err != nil {
			return err
		}

		if err := q.ResetTaskFailures(ctx, store.ResetTaskFailuresParams{Now: now, ID: id}); err != nil {
			return fmt.Errorf("resetting task %s: %w", id, err)
		}

		if err := transitionTask(ctx, q, now, id, TaskReady, BlockedNone, ""); err != nil {
			return err
		}

		if err := s.inbox.CloseRunReviewStallsTx(ctx, q, now, run.ID, "Work resumed on the Run."); err != nil {
			return err
		}

		return unblockDependents(ctx, q, now, id)
	})
}

// unblockDependents walks the dependents of a reopened Task and puts back to
// pending each one that was blocked only by dependencies that can now succeed.
func unblockDependents(ctx context.Context, q *store.Queries, now int64, id string) error {
	queue := []string{id}

	for len(queue) > 0 {
		deps, err := q.ListDependents(ctx, queue[0])
		if err != nil {
			return fmt.Errorf("listing dependents: %w", err)
		}

		queue = queue[1:]

		for _, d := range deps {
			t, err := q.GetTask(ctx, d.ID)
			if err != nil {
				return notFound(err, "task", d.ID)
			}

			if TaskStatus(t.Status) != TaskBlocked || BlockedReason(t.BlockedReason.String) != BlockedDependencyFailed {
				continue
			}

			states, err := q.ListDependencyStates(ctx, d.ID)
			if err != nil {
				return fmt.Errorf("reading the dependencies of %s: %w", d.ID, err)
			}

			if slices.ContainsFunc(states, func(st store.ListDependencyStatesRow) bool {
				return depState{TaskStatus(st.Status), BlockedReason(st.BlockedReason.String)}.neverSucceeds()
			}) {
				continue
			}

			if err := transitionTask(ctx, q, now, d.ID, TaskPending, BlockedNone, ""); err != nil {
				return err
			}

			queue = append(queue, d.ID)
		}
	}

	return nil
}

// blockDependents walks the dependents of a Task that will never succeed and
// blocks each pending or ready one, then its own dependents.
func blockDependents(ctx context.Context, q *store.Queries, now int64, id string) error {
	queue := []string{id}

	for len(queue) > 0 {
		deps, err := q.ListDependents(ctx, queue[0])
		if err != nil {
			return fmt.Errorf("listing dependents: %w", err)
		}

		queue = queue[1:]

		for _, d := range deps {
			st := TaskStatus(d.Status)
			if st != TaskPending && st != TaskReady {
				continue
			}

			if err := transitionTask(ctx, q, now, d.ID, TaskBlocked, BlockedDependencyFailed, ""); err != nil {
				return err
			}

			queue = append(queue, d.ID)
		}
	}

	return nil
}

// transitionTask moves a Task to "to" if the transition table allows it from
// the Task's current status; otherwise it reports ErrNotFound or ErrConflict.
func transitionTask(ctx context.Context, q *store.Queries, now int64, id string,
	to TaskStatus, reason BlockedReason, result string,
) error {
	_, e, err := moveTask(ctx, q, now, id, to, reason, result)
	if err != nil {
		return err
	}
	return emit(ctx, q, now, e)
}

// moveTask updates the Task and prepares its status event. Completion adds review data before emitting it.
func moveTask(ctx context.Context, q *store.Queries, now int64, id string, to TaskStatus, reason BlockedReason,
	result string,
) (store.Task, event, error) {
	current, err := q.GetTask(ctx, id)
	if err != nil {
		return store.Task{}, event{}, notFound(err, "task", id)
	}

	from := TaskStatus(current.Status)
	if !canTask(from, to) {
		return store.Task{}, event{}, fmt.Errorf("%w: task %s is %s, cannot become %s", ErrConflict, id, from, to)
	}

	finished := sql.NullInt64{}
	if to.terminal() {
		finished = sql.NullInt64{Int64: now, Valid: true}
	}

	n, err := q.TransitionTask(ctx, store.TransitionTaskParams{
		ToStatus: string(to), BlockedReason: nullString(string(reason)), Result: nullString(result),
		Now: now, FinishedAt: finished, ID: id, FromStatuses: taskFrom(to),
	})
	if err != nil {
		return store.Task{}, event{}, fmt.Errorf("moving task %s to %s: %w", id, to, err)
	}

	if n != 1 {
		return store.Task{}, event{}, fmt.Errorf("%w: task %s changed while becoming %s", ErrConflict, id, to)
	}

	// The reason is why a Task is blocked, or why it failed (its result), so a wake-up can say it (issue #303).
	why := string(reason)
	if to == TaskFailed {
		why = result
	}

	payload := map[string]any{"from": string(from), "to": string(to), "reason": why}
	return current, event{kind: EventTaskStatus, run: current.RunID, task: id, payload: payload}, nil
}

func (s *Service) transitionRun(ctx context.Context, q *store.Queries, now int64, id string, from, to RunStatus) error {
	return s.transitionRunWith(ctx, q, now, id, from, to, nil)
}

// transitionRunWith is transitionRun whose event carries payload.
func (s *Service) transitionRunWith(ctx context.Context, q *store.Queries, now int64, id string, from, to RunStatus,
	payload map[string]any,
) error {
	if !canRun(from, to) {
		return fmt.Errorf("%w: a run cannot go from %s to %s", ErrConflict, from, to)
	}

	n, err := q.TransitionRun(ctx, store.TransitionRunParams{
		ToStatus: string(to), Now: now, ID: id, FromStatus: string(from),
	})
	if err != nil {
		return fmt.Errorf("moving run %s to %s: %w", id, to, err)
	}

	if n == 1 {
		kind := EventRunFinished
		if to == RunCanceled {
			kind = EventRunCanceled
		}

		if err := s.inbox.CloseRunReviewStallsTx(ctx, q, now, id, "The Run "+string(to)+"."); err != nil {
			return err
		}

		return emit(ctx, q, now, event{kind: kind, run: id, payload: payload})
	}

	r, err := q.GetRun(ctx, id)
	if err != nil {
		return notFound(err, "run", id)
	}

	return fmt.Errorf("%w: run %s is %s, cannot become %s", ErrConflict, id, r.Status, to)
}

func notFound(err error, kind, id string) error { return storeutil.NotFound(err, kind, id) }

func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

func nullMillis(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}

	return sql.NullInt64{Int64: t.UnixMilli(), Valid: true}
}

func millis(ms int64) time.Time { return storeutil.Millis(ms) }

// splitNames reads names stored in order, separated by commas.
func splitNames(stored string) []string {
	if stored == "" {
		return nil
	}

	return strings.Split(stored, ",")
}

func optionalTime(v sql.NullInt64) *time.Time { return storeutil.OptionalMillis(v) }

func runFromRow(r store.Run) Run {
	return Run{
		ID: r.ID, Objective: r.Objective, Status: RunStatus(r.Status), CreatedBy: r.CreatedBy,
		Repo: r.Repo.String, RepoHost: r.RepoHost.String, Base: r.Base.String,
		CoordinatorTokenID: r.CoordinatorTokenID.String, ChatID: r.ChatID.String, Uses: splitUses(r.Uses),
		RoutedBy:  RoutedBy(r.RoutedBy.String),
		CreatedAt: millis(r.CreatedAt), UpdatedAt: millis(r.UpdatedAt), FinishedAt: optionalTime(r.FinishedAt),
	}
}

func taskFromRow(t store.Task) Task {
	return Task{
		ID: t.ID, RunID: t.RunID, Position: int(t.Position), Profile: t.Profile, Spec: t.Spec,
		Kind:    t.Kind,
		Runtime: t.Runtime.String, Model: t.Model.String, Effort: t.Effort.String,
		Status: TaskStatus(t.Status), BlockedReason: BlockedReason(t.BlockedReason.String),
		FailureCount: int(t.FailureCount), Result: t.Result.String,
		CreatedAt: millis(t.CreatedAt), UpdatedAt: millis(t.UpdatedAt), FinishedAt: optionalTime(t.FinishedAt),
		NotBefore: optionalTime(t.NotBefore), CancelRequestedAt: optionalTime(t.CancelRequestedAt),
		WaitingReason: waitingReason(t),
		Continues:     t.Continues.String, PushBranch: t.PushBranch.String, StartFrom: t.StartFrom.String,
		PRBase: t.PrBase.String,
	}
}

// waitingReason is why the Task waits, kept only while it is ready: a reason
// recorded before it went on is stale.
func waitingReason(t store.Task) string {
	if TaskStatus(t.Status) != TaskReady {
		return ""
	}

	return t.WaitingReason.String
}
