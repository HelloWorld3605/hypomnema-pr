package githubapp_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The commits of main in the scenarios of issue #1780: before is the commit the merge was made on, merge the merge
// commit of the Task's pull request, later a commit merged after it, and other a commit of another branch.
const (
	beforeSHA = "0b68aae0d60d35b0197062ac9a467a91a1855afe"
	mergeSHA  = "c124f20541cda6202d0a7db3e5def490f0b011f0"
	laterSHA  = "d7e1c0de5aee11223344556677889900aabbccdd"
	otherSHA  = "ee11ff2233445566778899aabbccddeeff001122"
)

// mainWorld is the App over a control plane with one open Run in a Bot's chat on kl3inIT/hypomnema, whose Task's
// pull request merged into main at mergeSHA, as the App's pull_request delivery says it (issue #1780).
type mainWorld struct {
	t    *testing.T
	svc  *orchestration.Service
	app  *githubapp.App
	gh   *githubapptest.GitHub
	chat string
	run  string
	task string
	// merged are the wake-ups that came with the merge's, after it.
	merged []string
}

func newMainWorld(t *testing.T) *mainWorld {
	t.Helper()

	w := newMainApp(t)
	w.chat, w.run, w.task = w.succeededTask(1777)
	w.merge(1777)

	return w
}

// newMainApp is the App, registered and installed, over a control plane with no Run yet, and main's commits.
func newMainApp(t *testing.T) *mainWorld {
	t.Helper()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	w := &mainWorld{t: t, gh: githubapptest.New(t)}
	w.svc = orchestration.New(db, platform.SystemClock{}, platform.NewID)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keys, w.svc.Profiles().ProvidersUsingKeyRef)
	w.app = githubapp.New(w.svc, secrets, "https://hypomnema.example", w.gh.Client(), slog.New(slog.DiscardHandler))

	registration, _, err := w.app.StartRegistration()
	require.NoError(t, err)
	u, err := url.Parse(registration)
	require.NoError(t, err)
	require.NoError(t, w.app.CompleteRegistration(ctx, u.Query().Get("state"), "the-manifest-code"))
	require.NoError(t, w.app.SyncInstallations(ctx))

	w.gh.MainCommit(beforeSHA, "")
	w.gh.MainCommit(mergeSHA, beforeSHA)
	w.gh.MainCommit(laterSHA, mergeSHA)
	w.gh.MainHead(mergeSHA)

	return w
}

// merge delivers that pull request number merged into main at mergeSHA, as GitHub sends it, and checks the
// coordinator is told it merged and waits for the CI on main.
func (w *mainWorld) merge(number int) {
	w.t.Helper()

	pr := fmt.Sprintf("https://github.com/kl3inIT/hypomnema/pull/%d", number)

	require.Equal(w.t, http.StatusAccepted, w.deliver("pull_request", fmt.Sprintf("merged-%d", number),
		[]byte(fmt.Sprintf(`{"action":"closed","installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},
		"pull_request":{"number":%d,"state":"closed","merged":true,"merge_commit_sha":%q,
		"head":{"sha":%q,"ref":"hyp/%s"},"base":{"ref":"main"}}}`, number, mergeSHA, githubapptest.Head, w.task))))

	merged := w.wakes(w.chat)
	require.NotEmpty(w.t, merged)
	require.Contains(w.t, merged[0], "Pull request "+pr+" of task "+w.task+" (run "+w.run+") merged into main at "+
		mergeSHA[:12]+". If what comes next waits for the CI on main, keep the Run open")

	w.merged = merged[1:]
}

// succeededTask makes an open Run in a chat of its own whose Task's worker reported pull request number and
// succeeded; the control plane finds it open. It returns the chat, the Run and the Task, the wake-ups so far
// delivered.
func (w *mainWorld) succeededTask(number int) (string, string, string) {
	w.t.Helper()

	ctx := w.t.Context()

	chat, err := w.svc.CreateChat(ctx, "", "Ship it")
	require.NoError(w.t, err)
	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "Ship it", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema",
	})
	require.NoError(w.t, err)

	task := w.runTask(run.ID, orchestration.NewTask{Ref: "fix", Profile: "implementer", Spec: "fix the bug"}, number)

	// The minute's pass finds it open.
	open := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
		return *f.Hint, githost.RequestState{Status: githost.RequestOpen, Head: githubapptest.Head}, nil
	}
	require.NoError(w.t, w.svc.FollowPullRequests(ctx, open, true))

	ended := w.wakes(chat.ID)
	require.Len(w.t, ended, 1, "the Task's end")

	return chat.ID, run.ID, task
}

// runTask adds nt to the Run and runs it on a node of its own until it succeeds, its worker reporting pull request
// number. It returns the Task.
func (w *mainWorld) runTask(run string, nt orchestration.NewTask, number int) string {
	w.t.Helper()

	ctx := w.t.Context()
	pr := fmt.Sprintf("https://github.com/kl3inIT/hypomnema/pull/%d", number)

	_, err := w.svc.Profiles().ApplyProvider(ctx, "",
		"name: model-gateway\nkind: model_gateway\nmodels: [claude-opus-5-5]\n")
	require.NoError(w.t, err)
	_, _, err = w.svc.Profiles().ApplyProfile(ctx, "",
		"name: implementer\ndescription: d\nruntime: claude\nmodel: {provider: model-gateway}\n")
	require.NoError(w.t, err)

	tasks, err := w.svc.CreateTasks(ctx, run, []orchestration.NewTask{nt})
	require.NoError(w.t, err)

	task := tasks[0]

	node, _, err := w.svc.AddNode(ctx, "node_"+task.ID, 4)
	require.NoError(w.t, err)
	require.NoError(w.t, w.svc.NodeHello(ctx, node.ID, orchestration.Hello{
		TaskBranches: true, WorktreeRoot: "/srv/wt", Runtimes: []orchestration.RuntimeInfo{
			{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"},
		},
	}))
	require.NoError(w.t, w.svc.NodeHeartbeat(ctx, node.ID))

	d, err := w.svc.CreateDispatch(ctx, task.ID, orchestration.DispatchSpec{
		NodeID: node.ID, Worktree: "/srv/wt/" + task.ID, Runtime: "claude", AccountRef: profilestore.GatewayAccountRef,
	})
	require.NoError(w.t, err)

	call := orchestration.NodeCall{NodeID: node.ID, DispatchID: d.ID, RequestID: "req_" + d.ID + "_1"}
	acc, err := w.svc.AcceptDispatch(ctx, call)
	require.NoError(w.t, err)

	call.Epoch, call.RequestID = acc.Epoch, "req_"+d.ID+"_2"
	require.NoError(w.t, w.svc.ReportStarted(ctx, call, "pid:42@1", "sess_1"))

	code := 0
	call.RequestID = "req_" + d.ID + "_3"
	require.NoError(w.t, w.svc.ReportFinished(ctx, call, orchestration.Outcome{Result: orchestration.Result{
		Summary: "Opened the pull request; a review comes first.", Exit: orchestration.Exit{Kind: "exited", Code: &code},
		Evidence: []orchestration.Evidence{{Kind: "pull_request", Ref: pr}},
	}}))

	return task.ID
}

// deliver sends a delivery as GitHub does, signed with the App's secret, and returns the status answered.
func (w *mainWorld) deliver(event, id string, body []byte) int {
	w.t.Helper()

	req := httptest.NewRequestWithContext(w.t.Context(), http.MethodPost, githubapp.EventsPath,
		strings.NewReader(string(body)))
	req.Header.Set(githubapp.EventHeader, event)
	req.Header.Set(githubapp.DeliveryHeader, id)
	req.Header.Set(githubapp.SignatureHeader, githubapp.Sign(body, w.gh.Secret))

	rec := httptest.NewRecorder()
	w.app.ServeEvents(rec, req)

	return rec.Code
}

// wakes adds the wake-ups the Runs' events ask for, as the chats' loop does, and returns the texts of those chat
// has not been given yet, marking them given.
func (w *mainWorld) wakes(chat string) []string {
	w.t.Helper()

	_, err := w.svc.WakeChats(w.t.Context())
	require.NoError(w.t, err)

	msgs, err := w.svc.Undelivered(w.t.Context(), chat)
	require.NoError(w.t, err)

	var out []string

	for _, m := range msgs {
		if m.Kind == orchestration.ChatWake {
			out = append(out, m.Text)
		}

		require.NoError(w.t, w.svc.MarkDelivered(w.t.Context(), chat, m.Seq))
	}

	return out
}

// Scenario (issue #1780): the Bot's Task's pull request merged into main, and the Bot waits for main's CI on the
// merge commit before its next step. GitHub tells the App that each workflow's run on that push completed, with no
// pull request named. While one still runs nobody is woken; once the last ends, the Bot is woken once, with the
// conclusion, each run's id and page, the commit and the pull request it merged. The same delivery sent again, and the
// check suite's delivery for the same commit after it, wake nobody again.
func TestCIOnMainForTheMergeCommitWakesTheRunOnce(t *testing.T) {
	t.Parallel()

	w := newMainWorld(t)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "SUCCESS"},
		githubapptest.Run{Name: "Docs", ID: 47048733690})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")))
	assert.Empty(t, w.wakes(w.chat), "the Docs workflow still runs")

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "SUCCESS"},
		githubapptest.Run{Name: "Docs", ID: 47048733690, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-docs",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733690, "success")))

	got := w.wakes(w.chat)
	require.Len(t, got, 1)
	assert.Equal(t, "CI on main passed at "+mergeSHA[:12]+", the merge of pull request "+
		"https://github.com/kl3inIT/hypomnema/pull/1777 of task "+w.task+" (run "+w.run+"). Workflow runs: CI success "+
		"(run 47048733681, https://github.com/kl3inIT/hypomnema/actions/runs/47048733681); Docs success (run "+
		"47048733690, https://github.com/kl3inIT/hypomnema/actions/runs/47048733690). Go on with what waited for it, "+
		"then finish the Run if nothing else is left: hypomnema runs show "+w.run+" --json", got[0])

	assert.Equal(t, http.StatusOK, w.deliver("workflow_run", "push-docs",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733690, "success")), "handled before")
	assert.Equal(t, http.StatusAccepted, w.deliver("check_suite", "push-suite",
		githubapptest.PushCheckSuiteCompleted(mergeSHA, beforeSHA, "success")))
	assert.Empty(t, w.wakes(w.chat), "woken once for the merge commit")

	reads, _ := w.gh.CommitReads()
	assert.Equal(t, 3, reads, "read once when the merge was recorded, then for each completion until the Run was "+
		"told, not after")
}

// Scenario (issue #1780): main's CI ends at a commit that does not contain the merge, at a commit of another branch,
// and at a commit before the merge: nobody is woken. It then ends, failing, at a later commit of main that contains
// the merge before the merge commit's own CI ended: the Bot is woken with that commit, the merge it contains and what
// failed; the merge commit's own run ending after it wakes nobody again.
func TestCIOnALaterMainCommitThatContainsTheMergeCounts(t *testing.T) {
	t.Parallel()

	w := newMainWorld(t)

	w.gh.MainCommit(otherSHA, beforeSHA)
	w.gh.MainCI(otherSHA, githubapptest.Run{Name: "CI", ID: 1, Conclusion: "SUCCESS"})
	w.gh.MainCI(beforeSHA, githubapptest.Run{Name: "CI", ID: 2, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-other",
		githubapptest.PushWorkflowRunCompleted(otherSHA, 1, "success")))
	require.Equal(t, http.StatusAccepted, w.deliver("check_suite", "push-before",
		githubapptest.PushCheckSuiteCompleted(beforeSHA, "", "success")))

	branch := strings.Replace(string(githubapptest.PushWorkflowRunCompleted(mergeSHA, 3, "success")),
		`"head_branch":"main"`, `"head_branch":"hyp/tsk_other"`, 1)
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-branch", []byte(branch)))

	assert.Empty(t, w.wakes(w.chat), "an unrelated commit wakes nobody")

	reads, compares := w.gh.CommitReads()
	assert.Equal(t, 1, reads, "the merge commit, once, when the merge was recorded; nothing of a commit that does "+
		"not contain the merge")
	assert.Equal(t, 2, compares, "the two commits of main are compared with the merge; the branch's is not")

	w.gh.MainCI(laterSHA, githubapptest.Run{Name: "CI", ID: 47048799999, Conclusion: "FAILURE"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-later",
		githubapptest.PushWorkflowRunCompleted(laterSHA, 47048799999, "failure")))

	got := w.wakes(w.chat)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "CI on main failed at "+laterSHA[:12]+", which contains "+mergeSHA[:12]+
		", the merge of pull request https://github.com/kl3inIT/hypomnema/pull/1777 of task "+w.task)
	assert.Contains(t, got[0], "Failed: CI. Workflow runs: CI failure (run 47048799999, "+
		"https://github.com/kl3inIT/hypomnema/actions/runs/47048799999).")

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-merge",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")))
	assert.Empty(t, w.wakes(w.chat), "the Run was told once of the CI after this merge")
}

// Scenario (issue #1780): a concurrency group canceled the merge commit's run when a later commit landed; that wakes
// nobody, and the later commit's run, which contains the merge, does.
func TestACanceledRunOnTheMergeCommitWaitsForALaterCommit(t *testing.T) {
	t.Parallel()

	w := newMainWorld(t)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 10, Conclusion: "CANCELLED"}) //nolint:misspell // GitHub's
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-canceled",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 10, "cancelled"))) //nolint:misspell // GitHub's
	assert.Empty(t, w.wakes(w.chat))

	w.gh.MainCI(laterSHA, githubapptest.Run{Name: "CI", ID: 11, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-later",
		githubapptest.PushWorkflowRunCompleted(laterSHA, 11, "success")))

	got := w.wakes(w.chat)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "CI on main passed at "+laterSHA[:12]+", which contains "+mergeSHA[:12])
}

// Scenario (issue #1780): the Bot finished its Run after the merge; main's CI on the merge commit then ends. The
// finished Run is not woken, and GitHub is not read for it.
func TestAFinishedRunIsNotWokenByCIOnMain(t *testing.T) {
	t.Parallel()

	w := newMainWorld(t)
	require.NoError(t, w.svc.FinishRun(t.Context(), w.run))
	w.wakes(w.chat)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")))

	assert.Empty(t, w.wakes(w.chat))

	reads, compares := w.gh.CommitReads()
	assert.Equal(t, 1, reads+compares, "no Run waits: GitHub is not read after the merge's own read")
}

// Scenario (review round 1 of PR #1783): GitHub does not keep the order of its deliveries ("Webhook deliveries are
// out of order", docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/troubleshooting-webhooks). Main's
// CI on the merge commit completes, and both its deliveries come, before the pull_request delivery that says the
// pull request merged. Once the merge is recorded the merge commit's CI, already ended, wakes the Run exactly once;
// the completion sent again after it wakes nobody again.
func TestReviewCompletionBeforeMergeDelivery(t *testing.T) {
	t.Parallel()

	w := newMainApp(t)
	w.chat, w.run, w.task = w.succeededTask(1777)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")))
	require.Equal(t, http.StatusAccepted, w.deliver("check_suite", "push-suite",
		githubapptest.PushCheckSuiteCompleted(mergeSHA, beforeSHA, "success")))
	assert.Empty(t, w.wakes(w.chat), "nothing merged yet")

	w.merge(1777)
	require.Len(t, w.merged, 1, "the merge commit's CI had ended: one wake-up with the merge's")
	assert.Contains(t, w.merged[0], "CI on main passed at "+mergeSHA[:12]+", the merge of pull request "+
		"https://github.com/kl3inIT/hypomnema/pull/1777 of task "+w.task)

	assert.Equal(t, http.StatusOK, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")), "handled before")
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci-again",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")))
	assert.Empty(t, w.wakes(w.chat), "never two")
}

// Scenario (review round 1 of PR #1783): main's CI passed on the merge commit while a side workflow's run was
// canceled. A canceled run does not hide the green one: the Run is woken, with passed.
func TestReviewMixedCancelAndSuccess(t *testing.T) {
	t.Parallel()

	w := newMainWorld(t)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 20, Conclusion: "SUCCESS"},
		githubapptest.Run{Name: "Docs", ID: 21, Conclusion: "CANCELLED"}) //nolint:misspell // GitHub's value
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 20, "success")))

	got := w.wakes(w.chat)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "CI on main passed at "+mergeSHA[:12])
}

// Scenario (review round 1 of PR #1783): main's CI on the merge commit ended before anything said the pull request
// merged, and no pull_request delivery comes: the minute's read of the followed pull request finds it merged. The
// pass then reads the merge commit's CI once and wakes the Run once; the next passes read it no more.
func TestTheMinutesReadOfAMergeReadsItsEndedCIOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newMainApp(t)
	w.chat, w.run, w.task = w.succeededTask(1777)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")))

	merged := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
		return *f.Hint, githost.RequestState{
			Status: githost.RequestMerged, Head: githubapptest.Head, Base: "main", MergeCommit: mergeSHA,
		}, nil
	}
	require.NoError(t, w.svc.FollowPullRequests(ctx, merged, true))
	require.NoError(t, w.app.ReadMergedCI(ctx))

	got := w.wakes(w.chat)
	require.Len(t, got, 2, "the merge, then the CI on main")
	assert.Contains(t, got[1], "CI on main passed at "+mergeSHA[:12])

	before, _ := w.gh.CommitReads()
	require.NoError(t, w.app.ReadMergedCI(ctx))
	after, _ := w.gh.CommitReads()
	assert.Equal(t, before, after, "read once")
	assert.Empty(t, w.wakes(w.chat))
}

// Scenario (review round 1 of PR #1783): the minute's read finds the pull request merged while main's CI on the merge
// commit still runs. Its read finds nothing to tell and is not repeated; the completion that comes later tells it.
func TestTheMinutesReadOfAMergeWhoseCIRunsLeavesItToTheCompletion(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newMainApp(t)
	w.chat, w.run, w.task = w.succeededTask(1777)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681})

	merged := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
		return *f.Hint, githost.RequestState{
			Status: githost.RequestMerged, Head: githubapptest.Head, Base: "main", MergeCommit: mergeSHA,
		}, nil
	}
	require.NoError(t, w.svc.FollowPullRequests(ctx, merged, true))
	require.NoError(t, w.app.ReadMergedCI(ctx))
	require.NoError(t, w.app.ReadMergedCI(ctx))
	require.Len(t, w.wakes(w.chat), 1, "the merge alone")

	reads, _ := w.gh.CommitReads()
	assert.Equal(t, 1, reads)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "FAILURE"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "failure")))

	got := w.wakes(w.chat)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "CI on main failed at "+mergeSHA[:12])
}

// mergedRead is the minute's read of a followed pull request that finds it merged into main at mergeSHA.
func mergedRead(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
	return *f.Hint, githost.RequestState{
		Status: githost.RequestMerged, Head: githubapptest.Head, Base: "main", MergeCommit: mergeSHA,
	}, nil
}

// Scenario (review round 2 of PR #1783): a Task's pull request merged while main's CI on the merge commit ran, and
// its completion woke that Task's Run. A Task that continues it, on the same branch and pull request (issue #690),
// then succeeds; the minute's pass records its merge before any pass ran after that wake-up. The continuing Task waits
// on its own, and its read of that green CI wakes it once.
func TestReviewContinuedTaskMissesCompletedCI(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newMainApp(t)
	w.chat, w.run, w.task = w.succeededTask(1777)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681})
	require.NoError(t, w.svc.FollowPullRequests(ctx, mergedRead, true))
	require.NoError(t, w.app.ReadMergedCI(ctx))
	require.Len(t, w.wakes(w.chat), 1, "the merge")

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 47048733681, Conclusion: "SUCCESS"})
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-ci",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 47048733681, "success")))

	first := w.wakes(w.chat)
	require.Len(t, first, 1)
	assert.Contains(t, first[0], "CI on main passed at "+mergeSHA[:12]+", the merge of pull request "+
		"https://github.com/kl3inIT/hypomnema/pull/1777 of task "+w.task)

	next := w.runTask(w.run, orchestration.NewTask{
		Ref: "more", Profile: "implementer", Spec: "address the review", Continues: w.task,
	}, 1777)
	require.NoError(t, w.svc.FollowPullRequests(ctx, mergedRead, true))
	require.NoError(t, w.app.ReadMergedCI(ctx))
	require.NoError(t, w.app.ReadMergedCI(ctx))

	waits, err := w.svc.OpenMergedCIWaits(ctx)
	require.NoError(t, err)
	assert.Empty(t, waits, "the continuing Task was told")

	got := strings.Join(w.wakes(w.chat), "\n")
	assert.Contains(t, got, "CI on main passed at "+mergeSHA[:12]+", the merge of pull request "+
		"https://github.com/kl3inIT/hypomnema/pull/1777 of task "+next)
}

// Scenario (review round 2 of PR #1783): a concurrency group canceled main's run on the merge commit, and the next
// commit of main, which contains it, went green; both of its completions came before the delivery that says the pull
// request merged. Recording the merge reads the merge commit's CI, finds it only canceled, and then main's head, which
// contains the merge: the Run is woken exactly once, with that commit's CI.
func TestReviewDescendantCompletionBeforeMergeDelivery(t *testing.T) {
	t.Parallel()

	w := newMainApp(t)
	w.chat, w.run, w.task = w.succeededTask(1777)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 30, Conclusion: "CANCELLED"}) //nolint:misspell // GitHub's
	w.gh.MainCI(laterSHA, githubapptest.Run{Name: "CI", ID: 31, Conclusion: "SUCCESS"})
	w.gh.MainHead(laterSHA)

	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-canceled",
		githubapptest.PushWorkflowRunCompleted(mergeSHA, 30, "cancelled"))) //nolint:misspell // GitHub's value
	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-later",
		githubapptest.PushWorkflowRunCompleted(laterSHA, 31, "success")))
	require.Equal(t, http.StatusAccepted, w.deliver("check_suite", "push-later-suite",
		githubapptest.PushCheckSuiteCompleted(laterSHA, mergeSHA, "success")))
	assert.Empty(t, w.wakes(w.chat), "nothing merged yet")

	w.merge(1777)
	require.Len(t, w.merged, 1, "exactly one wake-up, with the merge's")
	assert.Contains(t, w.merged[0], "CI on main passed at "+laterSHA[:12]+", which contains "+mergeSHA[:12])

	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "push-later-again",
		githubapptest.PushWorkflowRunCompleted(laterSHA, 31, "success")))
	assert.Empty(t, w.wakes(w.chat), "never two")
}

// Scenario (issue #1788): two pull requests wait on the same merge commit on two base branches (main and release).
// The merge commit's CI was canceled, main moved on to a green commit, and release did not move. ReadMergedCI groups
// catch-up by (repo, merge commit, base): main's Run is woken with main's head, and release's Run is not woken from
// main's commit.
func TestReviewCatchUpKeepsBaseBranchesSeparate(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newMainApp(t)

	mainChat, _, mainTask := w.succeededTask(1777)
	releaseChat, _, _ := w.succeededTask(1778)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 40, Conclusion: "CANCELLED"}) //nolint:misspell // GitHub's
	w.gh.MainCI(laterSHA, githubapptest.Run{Name: "CI", ID: 41, Conclusion: "SUCCESS"})
	w.gh.MainHead(laterSHA)
	w.gh.BranchHead("release", mergeSHA)

	mergedByPR := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
		base := "main"
		if f.Hint.Number == 1778 {
			base = "release"
		}

		return *f.Hint, githost.RequestState{
			Status: githost.RequestMerged, Head: githubapptest.Head, Base: base, MergeCommit: mergeSHA,
		}, nil
	}
	require.NoError(t, w.svc.FollowPullRequests(ctx, mergedByPR, true))
	require.Len(t, w.wakes(mainChat), 1, "main's merge wake")
	require.Len(t, w.wakes(releaseChat), 1, "release's merge wake")

	require.NoError(t, w.app.ReadMergedCI(ctx))

	mainGot := w.wakes(mainChat)
	require.Len(t, mainGot, 1, "main's Run wakes from main's head")
	assert.Contains(t, mainGot[0], "CI on main passed at "+laterSHA[:12]+", which contains "+mergeSHA[:12]+
		", the merge of pull request https://github.com/kl3inIT/hypomnema/pull/1777 of task "+mainTask)

	assert.Empty(t, w.wakes(releaseChat), "release's Run must not be woken from main's head")

	waits, err := w.svc.OpenMergedCIWaits(ctx)
	require.NoError(t, err)
	require.Len(t, waits, 1, "release still waits")
	assert.Equal(t, "release", waits[0].Base)
}

// Scenario (issue #1788): two pull requests wait on the same merge commit on main and release, whose own CI was
// canceled, and each base branch moved on to its own descendant commit with a different CI outcome. ReadMergedCI reads
// each base branch's own head and wakes each Run with its own branch's commit and conclusion.
func TestCatchUpReadsEachBaseBranchHeadIndependently(t *testing.T) {
	t.Parallel()

	const releaseSHA = "f0e1d2c3b4a5968778695a4b3c2d1e0f12345678"

	ctx := t.Context()
	w := newMainApp(t)

	mainChat, _, mainTask := w.succeededTask(1777)
	releaseChat, _, releaseTask := w.succeededTask(1778)

	w.gh.MainCommit(releaseSHA, mergeSHA)
	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 50, Conclusion: "CANCELLED"}) //nolint:misspell // GitHub's
	w.gh.MainCI(laterSHA, githubapptest.Run{Name: "CI", ID: 51, Conclusion: "SUCCESS"})
	w.gh.MainCI(releaseSHA, githubapptest.Run{Name: "CI", ID: 52, Conclusion: "FAILURE"})
	w.gh.MainHead(laterSHA)
	w.gh.BranchHead("release", releaseSHA)

	mergedByPR := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
		base := "main"
		if f.Hint.Number == 1778 {
			base = "release"
		}

		return *f.Hint, githost.RequestState{
			Status: githost.RequestMerged, Head: githubapptest.Head, Base: base, MergeCommit: mergeSHA,
		}, nil
	}
	require.NoError(t, w.svc.FollowPullRequests(ctx, mergedByPR, true))
	require.Len(t, w.wakes(mainChat), 1, "main's merge wake")
	require.Len(t, w.wakes(releaseChat), 1, "release's merge wake")

	require.NoError(t, w.app.ReadMergedCI(ctx))

	mainGot := w.wakes(mainChat)
	require.Len(t, mainGot, 1)
	assert.Contains(t, mainGot[0], "CI on main passed at "+laterSHA[:12]+", which contains "+mergeSHA[:12]+
		", the merge of pull request https://github.com/kl3inIT/hypomnema/pull/1777 of task "+mainTask)

	releaseGot := w.wakes(releaseChat)
	require.Len(t, releaseGot, 1)
	assert.Contains(t, releaseGot[0], "CI on release failed at "+releaseSHA[:12]+", which contains "+mergeSHA[:12]+
		", the merge of pull request https://github.com/kl3inIT/hypomnema/pull/1778 of task "+releaseTask)
}

// Scenario (issue #1788): the webhook path (mergeRecorded) also groups waits by base branch when two pull requests
// share a merge commit across different base branches: main moved on to a green head while release stayed at the merge
// commit, so recording release's merge wakes main from main's head without falsely waking release.
func TestMergeRecordedCatchUpKeepsBaseBranchesSeparate(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newMainApp(t)

	mainChat, _, mainTask := w.succeededTask(1777)
	releaseChat, _, releaseTask := w.succeededTask(1778)

	w.gh.MainCI(mergeSHA, githubapptest.Run{Name: "CI", ID: 60, Conclusion: "CANCELLED"}) //nolint:misspell // GitHub's
	w.gh.MainCI(laterSHA, githubapptest.Run{Name: "CI", ID: 61, Conclusion: "SUCCESS"})
	w.gh.MainHead(laterSHA)
	w.gh.BranchHead("release", mergeSHA)

	// Record main's merge via FollowPullRequests (without ReadMergedCI yet) so main's wait exists first.
	mainMerged := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
		if f.Hint.Number == 1777 {
			return *f.Hint, githost.RequestState{
				Status: githost.RequestMerged, Head: githubapptest.Head, Base: "main", MergeCommit: mergeSHA,
			}, nil
		}

		return *f.Hint, githost.RequestState{Status: githost.RequestOpen, Head: githubapptest.Head}, nil
	}
	require.NoError(t, w.svc.FollowPullRequests(ctx, mainMerged, true))
	require.Len(t, w.wakes(mainChat), 1, "main's merge wake")

	// Now deliver the pull_request merged webhook for release at the same mergeSHA.
	require.Equal(t, http.StatusAccepted, w.deliver("pull_request", "merged-1778-release",
		[]byte(fmt.Sprintf(`{"action":"closed","installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},
		"pull_request":{"number":1778,"state":"closed","merged":true,"merge_commit_sha":%q,
		"head":{"sha":%q,"ref":"hyp/%s"},"base":{"ref":"release"}}}`, mergeSHA, githubapptest.Head, releaseTask))))

	mainGot := w.wakes(mainChat)
	require.Len(t, mainGot, 1, "main's Run wakes from main's head")
	assert.Contains(t, mainGot[0], "CI on main passed at "+laterSHA[:12]+", which contains "+mergeSHA[:12]+
		", the merge of pull request https://github.com/kl3inIT/hypomnema/pull/1777 of task "+mainTask)

	releaseGot := w.wakes(releaseChat)
	require.Len(t, releaseGot, 1, "release gets only the merge wake, not a CI wake from main")
	assert.Contains(t, releaseGot[0], "merged into release at "+mergeSHA[:12])
}
